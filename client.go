package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	model "github.com/goharbormaster/harbormaster/pkg/plugins"
)

// DockerClient is a Docker Engine API drydock: nodes are privileged
// containers (dind-style) running a systemd-capable image. Intended
// for demos, CI, and contributor testing — not production clusters.
type DockerClient struct {
	baseURL          string
	unixSocket       string
	httpClient       *http.Client
	additional       map[string]string
	operationTimeout time.Duration
	ipLookupTimeout  time.Duration
	ipPollInterval   time.Duration
}

func (c *DockerClient) Init(config model.PluginConfig) error {
	rawURL := strings.TrimSpace(config.Conn["baseURL"])
	if rawURL == "" {
		rawURL = defaultAPIBaseURL
	}
	c.additional = config.Additional
	c.operationTimeout = secondsSetting(config.Settings, "operationTimeoutSeconds", defaultOperationTimeout)
	c.ipLookupTimeout = secondsSetting(config.Settings, "ipLookupTimeoutSeconds", defaultIPLookupTimeout)
	c.ipPollInterval = secondsSetting(config.Settings, "ipPollIntervalSeconds", defaultIPPollInterval)

	transport := &http.Transport{}
	if strings.HasPrefix(rawURL, "unix://") {
		socketPath := strings.TrimPrefix(rawURL, "unix://")
		c.unixSocket = socketPath
		c.baseURL = "http://docker"
		transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socketPath)
		}
	} else {
		parsed, err := url.ParseRequestURI(rawURL)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			return fmt.Errorf("invalid 'baseURL' %q: must be http(s) URL or unix:///path", rawURL)
		}
		c.baseURL = strings.TrimRight(rawURL, "/")
	}
	c.httpClient = &http.Client{Timeout: c.operationTimeout, Transport: transport}
	return nil
}

// secondsSetting parses an integer-seconds plugin setting, falling
// back (with a warning) when unset, non-numeric, or non-positive.
func secondsSetting(settings map[string]string, key string, fallback time.Duration) time.Duration {
	raw, ok := settings[key]
	if !ok || strings.TrimSpace(raw) == "" {
		return fallback
	}
	secs, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || secs <= 0 {
		slog.Warn("ignoring invalid plugin setting value, using default",
			"key", key, "value", raw, "default", fallback.String())
		return fallback
	}
	return time.Duration(secs) * time.Second
}

func (c *DockerClient) opTimeout() time.Duration {
	if c.operationTimeout > 0 {
		return c.operationTimeout
	}
	return defaultOperationTimeout
}

func (c *DockerClient) ipTimeout() time.Duration {
	if c.ipLookupTimeout > 0 {
		return c.ipLookupTimeout
	}
	return defaultIPLookupTimeout
}

func (c *DockerClient) pollInterval() time.Duration {
	if c.ipPollInterval > 0 {
		return c.ipPollInterval
	}
	return defaultIPPollInterval
}

// splitImageRef splits an image reference into fromImage and tag
// for POST /images/create (digest references stay whole).
func splitImageRef(ref string) (name, tag string) {
	if strings.Contains(ref, "@") {
		return ref, ""
	}
	lastSlash := strings.LastIndex(ref, "/")
	lastColon := strings.LastIndex(ref, ":")
	if lastColon > lastSlash {
		return ref[:lastColon], ref[lastColon+1:]
	}
	return ref, ""
}

// imageRefVariants expands an image reference to the RepoTags
// spellings a daemon may report for it.
func imageRefVariants(ref string) map[string]bool {
	ref = strings.TrimSpace(ref)
	out := map[string]bool{ref: true}
	name, tag := splitImageRef(ref)
	full := name
	if tag != "" {
		full = name + ":" + tag
	}
	out[full] = true
	if tag == "" {
		out[ref+":latest"] = true
	}
	// Registry-less refs live under docker.io (library/ for
	// single-component names) in RepoTags.
	first := name
	if i := strings.Index(name, "/"); i >= 0 {
		first = name[:i]
	}
	if !strings.Contains(first, ".") && !strings.Contains(first, ":") && first != "localhost" {
		prefix := "docker.io/"
		if !strings.Contains(name, "/") {
			prefix += "library/"
		}
		base := prefix + name
		out[base] = true
		if tag != "" {
			out[base+":"+tag] = true
		} else {
			out[base+":latest"] = true
		}
	}
	return out
}

// imageExists reports whether the image is present locally. It
// lists images and matches RepoTags instead of using
// GET /images/{name}/json: escaped refs with slashes/colons route
// inconsistently across daemon versions (a 404 there once made a
// present image look missing — and a missing one look present).
func (c *DockerClient) imageExists(ctx context.Context, image string) (bool, error) {
	var list []struct {
		RepoTags []string `json:"RepoTags"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/images/json", nil, &list); err != nil {
		return false, err
	}
	want := imageRefVariants(image)
	for _, img := range list {
		for _, tag := range img.RepoTags {
			if want[tag] {
				return true, nil
			}
		}
	}
	return false, nil
}

// pullImage pulls an image, consuming the JSON progress stream and
// surfacing in-stream pull errors ({error}/{errorDetail} objects).
func (c *DockerClient) pullImage(ctx context.Context, image string) error {
	fromImage, tag := splitImageRef(image)
	q := url.Values{}
	q.Set("fromImage", fromImage)
	if tag != "" {
		q.Set("tag", tag)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/images/create?"+q.Encode(), nil)
	if err != nil {
		return fmt.Errorf("build pull request: %w", err)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("pull image %q: %w", image, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("pull image %q: HTTP %d: %s", image, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	dec := json.NewDecoder(resp.Body)
	for {
		var line struct {
			Status      string `json:"status"`
			Error       string `json:"error"`
			ErrorDetail struct {
				Message string `json:"message"`
			} `json:"errorDetail"`
		}
		if err := dec.Decode(&line); err != nil {
			if err == io.EOF {
				return nil
			}
			return fmt.Errorf("pull image %q: decode progress stream: %w", image, err)
		}
		if line.Error != "" || line.ErrorDetail.Message != "" {
			msg := line.Error
			if msg == "" {
				msg = line.ErrorDetail.Message
			}
			return fmt.Errorf("pull image %q: %s", image, msg)
		}
	}
}

// ensureImage pulls the image when it is not present locally and
// verifies it landed in the local image list afterwards.
func (c *DockerClient) ensureImage(ctx context.Context, image string) error {
	exists, err := c.imageExists(ctx, image)
	if err != nil {
		return fmt.Errorf("list images to check %q: %w", image, err)
	}
	if exists {
		return nil
	}
	slog.Info("image not present locally, pulling it", "image", image)
	if err := c.pullImage(ctx, image); err != nil {
		return err
	}
	exists, err = c.imageExists(ctx, image)
	if err != nil {
		return fmt.Errorf("list images after pulling %q: %w", image, err)
	}
	if !exists {
		return fmt.Errorf("pull of image %q finished but the image is still not present locally", image)
	}
	return nil
}

func (c *DockerClient) doJSON(ctx context.Context, method, path string, body any, out any) error {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("marshal request: %w", err)
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, reader)
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("%s %s: HTTP %d: %s", method, path, resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	if out != nil && len(respBody) > 0 {
		if err := json.Unmarshal(respBody, out); err != nil {
			return fmt.Errorf("decode %s %s response: %w", method, path, err)
		}
	}
	return nil
}
