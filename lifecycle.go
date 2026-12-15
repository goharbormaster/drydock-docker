package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	model "github.com/goharbormaster/harbormaster/pkg/plugins"
)

var errContainerNotFound = errors.New("container not found")

type containerSummary struct {
	ID     string   `json:"Id"`
	Names  []string `json:"Names"`
	Image  string   `json:"Image"`
	State  string   `json:"State"`
	Status string   `json:"Status"`
}

type containerInspect struct {
	ID    string `json:"Id"`
	Name  string `json:"Name"`
	State struct {
		Running bool `json:"Running"`
	} `json:"State"`
	NetworkSettings struct {
		Networks map[string]struct {
			IPAddress string `json:"IPAddress"`
		} `json:"Networks"`
	} `json:"NetworkSettings"`
	Config struct {
		Image string `json:"Image"`
	} `json:"Config"`
	HostConfig struct {
		CgroupnsMode string   `json:"CgroupnsMode"`
		Binds        []string `json:"Binds"`
	} `json:"HostConfig"`
}

// systemdHostEnabled reports the systemdHost additional field:
// default on (empty = on), only an explicit "false" disables it.
func (c *DockerClient) systemdHostEnabled() bool {
	return !strings.EqualFold(strings.TrimSpace(c.additional["systemdHost"]), "false")
}

// hasSystemdHostSetup reports whether a container was created with
// the systemd host-mode setup. Those settings are create-time only,
// so a mismatch can only be fixed by recreating the container.
func hasSystemdHostSetup(insp *containerInspect) bool {
	if insp == nil || insp.HostConfig.CgroupnsMode != "host" {
		return false
	}
	for _, b := range insp.HostConfig.Binds {
		if strings.HasPrefix(b, "/sys/fs/cgroup:/sys/fs/cgroup") {
			return true
		}
	}
	return false
}

func (c *DockerClient) findContainer(ctx context.Context, name string) (*containerSummary, error) {
	var list []containerSummary
	if err := c.doJSON(ctx, http.MethodGet, "/containers/json?all=true", nil, &list); err != nil {
		return nil, err
	}
	want := "/" + name
	for i := range list {
		for _, n := range list[i].Names {
			if n == want || n == name {
				return &list[i], nil
			}
		}
	}
	return nil, errContainerNotFound
}

func (c *DockerClient) inspect(ctx context.Context, id string) (*containerInspect, error) {
	var out containerInspect
	if err := c.doJSON(ctx, http.MethodGet, "/containers/"+url.PathEscape(id)+"/json", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *DockerClient) ensureVolumes(ctx context.Context, vmName string, disks []model.Disk) ([]string, []string, error) {
	// Returns bind strings and created volume names (for cleanup).
	var binds, volumes []string
	for i, disk := range disks {
		if i == 0 {
			continue // root disk = image filesystem
		}
		volName := strings.TrimSpace(disk.DiskConfig["volume"])
		if volName == "" {
			volName = fmt.Sprintf("%s-data-%d", vmName, i)
		}
		var created struct {
			Name string `json:"Name"`
		}
		body := map[string]any{
			"Name":   volName,
			"Labels": map[string]string{"harbormaster.io/managed-by": "harbormaster-drydock-docker"},
		}
		if err := c.doJSON(ctx, http.MethodPost, "/volumes/create", body, &created); err != nil {
			return nil, nil, fmt.Errorf("create volume %q: %w", volName, err)
		}
		binds = append(binds, fmt.Sprintf("%s:/mnt/data%d", volName, i))
		volumes = append(volumes, volName)
	}
	return binds, volumes, nil
}

func (c *DockerClient) CreateVM(cfg model.CreateVMArgs) error {
	ctx, cancel := context.WithTimeout(context.Background(), c.opTimeout())
	defer cancel()

	existing, err := c.findContainer(ctx, cfg.Name)
	if err != nil && !errors.Is(err, errContainerNotFound) {
		return fmt.Errorf("looking up container %q: %w", cfg.Name, err)
	}
	if existing != nil {
		recreate := cfg.Force
		if !recreate {
			// Cgroup namespace/binds are create-time settings: a
			// container created without systemd host mode exits
			// (255) forever if merely resumed. When the wanted
			// mode differs from the existing container's setup,
			// recreate it instead of resuming the broken one.
			if insp, ierr := c.inspect(ctx, existing.ID); ierr == nil {
				if hasSystemdHostSetup(insp) != c.systemdHostEnabled() {
					slog.Warn("container systemd host mode differs from configured setting, recreating it", "cluster", cfg.ClusterName, "name", cfg.Name, "wantSystemdHost", c.systemdHostEnabled(), "hasSystemdHost", hasSystemdHostSetup(insp))
					recreate = true
				}
			} else {
				slog.Warn("inspecting existing container failed, resuming it", "name", cfg.Name, "error", ierr)
			}
		}
		if !recreate {
			slog.Info("container already exists and force=false, resuming it", "cluster", cfg.ClusterName, "name", cfg.Name, "id", existing.ID)
			return c.startContainer(ctx, existing.ID)
		}
		if err := c.deleteContainer(ctx, existing.ID); err != nil {
			return fmt.Errorf("deleting existing container %q for recreate: %w", cfg.Name, err)
		}
	}

	image := strings.TrimSpace(cfg.Template)
	if image == "" {
		image = strings.TrimSpace(c.additional["image"])
	}
	if image == "" {
		return fmt.Errorf("no image given: set the deploy template or the image additional field")
	}
	network := strings.TrimSpace(c.additional["network"])
	if len(cfg.Networks) > 0 {
		if v := strings.TrimSpace(cfg.Networks[0].NetworkConfig["network"]); v != "" {
			network = v
		}
	}
	if network == "" {
		network = "bridge"
	}
	if err := c.ensureImage(ctx, image); err != nil {
		return err
	}
	binds, _, err := c.ensureVolumes(ctx, cfg.Name, cfg.Disks)
	if err != nil {
		return err
	}
	hostConfig := map[string]any{
		"Privileged":  true,
		"NetworkMode": network,
	}
	// Systemd host mode (default on): systemd containers exit
	// immediately (255) unless they see the host cgroup hierarchy —
	// the known recipe is --privileged --cgroupns=host
	// -v /sys/fs/cgroup:/sys/fs/cgroup. Uncheck the field for
	// images that do not run systemd.
	if c.systemdHostEnabled() {
		hostConfig["CgroupnsMode"] = "host"
		binds = append(binds, "/sys/fs/cgroup:/sys/fs/cgroup")
	}
	if len(binds) > 0 {
		hostConfig["Binds"] = binds
	}
	resources := map[string]any{}
	if cfg.CPU > 0 {
		resources["NanoCPUs"] = int64(cfg.CPU) * 1_000_000_000
	}
	if cfg.RAM > 0 {
		resources["Memory"] = int64(cfg.RAM) * 1024 * 1024
	}
	if len(resources) > 0 {
		hostConfig["Resources"] = resources
	}
	body := map[string]any{
		"Image":      image,
		"Hostname":   cfg.Name,
		"Labels":     map[string]string{"harbormaster.io/cluster": cfg.ClusterName},
		"HostConfig": hostConfig,
	}
	var created struct {
		ID string `json:"Id"`
	}
	slog.Info("creating container", "cluster", cfg.ClusterName, "name", cfg.Name, "image", image)
	createPath := "/containers/create?name=" + url.QueryEscape(cfg.Name)
	err = c.doJSON(ctx, http.MethodPost, createPath, body, &created)
	if err != nil && isMissingImageError(err) {
		// Image vanished (or was never inspected successfully):
		// pull it and retry the create once.
		slog.Info("image missing at create time, pulling and retrying", "image", image)
		if perr := c.ensureImage(ctx, image); perr != nil {
			return perr
		}
		err = c.doJSON(ctx, http.MethodPost, createPath, body, &created)
	}
	if err != nil {
		return fmt.Errorf("create container %q: %w", cfg.Name, err)
	}
	return c.startContainer(ctx, created.ID)
}

// isMissingImageError reports whether a daemon error means the
// referenced image is not present locally.
func isMissingImageError(err error) bool {
	msg := err.Error()
	lower := strings.ToLower(msg)
	return strings.Contains(msg, "No such image") ||
		(strings.Contains(msg, "HTTP 404") && strings.Contains(lower, "image"))
}

// isNotModifiedError reports whether a daemon error is HTTP 304.
// Docker returns 304 when starting an already-running container (or
// stopping an already-stopped one): the desired power state is
// already reached, so this is success, not a failure — resuming a
// running container on redeploy/retry hit exactly this.
func isNotModifiedError(err error) bool {
	return err != nil && strings.Contains(err.Error(), "HTTP 304")
}

func (c *DockerClient) startContainer(ctx context.Context, id string) error {
	if err := c.doJSON(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/start", nil, nil); err != nil {
		if isNotModifiedError(err) {
			return nil
		}
		return err
	}
	return nil
}

func (c *DockerClient) deleteContainer(ctx context.Context, id string) error {
	return c.doJSON(ctx, http.MethodDelete, "/containers/"+url.PathEscape(id)+"?force=true", nil, nil)
}

func (c *DockerClient) cleanupVolumes(ctx context.Context, vmName string) {
	var list struct {
		Volumes []struct {
			Name string `json:"Name"`
		} `json:"Volumes"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/volumes", nil, &list); err != nil {
		return
	}
	prefix := vmName + "-data-"
	for _, v := range list.Volumes {
		if strings.HasPrefix(v.Name, prefix) {
			_ = c.doJSON(ctx, http.MethodDelete, "/volumes/"+url.PathEscape(v.Name)+"?force=true", nil, nil)
		}
	}
}

func (c *DockerClient) DeleteVM(cfg model.DeleteVMArgs) error {
	ctx, cancel := context.WithTimeout(context.Background(), c.opTimeout())
	defer cancel()
	found, err := c.findContainer(ctx, cfg.Name)
	if err != nil {
		if errors.Is(err, errContainerNotFound) {
			slog.Debug("container not found, skipping deletion", "cluster", cfg.ClusterName, "name", cfg.Name)
			return nil
		}
		return fmt.Errorf("looking up container %q: %w", cfg.Name, err)
	}
	if err := c.deleteContainer(ctx, found.ID); err != nil {
		return fmt.Errorf("deleting container %q: %w", cfg.Name, err)
	}
	c.cleanupVolumes(ctx, cfg.Name)
	slog.Info("deleted container", "cluster", cfg.ClusterName, "name", cfg.Name, "id", found.ID)
	return nil
}

func (c *DockerClient) GetVMIP(cfg model.VMArgs) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), c.ipTimeout())
	defer cancel()
	found, err := c.findContainer(ctx, cfg.Name)
	if err != nil {
		return "", err
	}
	preferred := strings.TrimSpace(c.additional["network"])
	for {
		insp, err := c.inspect(ctx, found.ID)
		if err != nil {
			return "", err
		}
		if ip := pickIP(insp, preferred); ip != "" {
			return ip, nil
		}
		select {
		case <-ctx.Done():
			return "", fmt.Errorf("timed out waiting for an IP for container %q", cfg.Name)
		case <-time.After(c.pollInterval()):
		}
	}
}

func pickIP(insp *containerInspect, preferred string) string {
	if n, ok := insp.NetworkSettings.Networks[preferred]; ok && n.IPAddress != "" {
		return n.IPAddress
	}
	for _, n := range insp.NetworkSettings.Networks {
		if n.IPAddress != "" {
			return n.IPAddress
		}
	}
	return ""
}

func (c *DockerClient) StartVM(cfg model.VMArgs) error {
	ctx, cancel := context.WithTimeout(context.Background(), c.opTimeout())
	defer cancel()
	found, err := c.findContainer(ctx, cfg.Name)
	if err != nil {
		return err
	}
	return c.startContainer(ctx, found.ID)
}

func (c *DockerClient) StopVM(cfg model.VMArgs) error {
	ctx, cancel := context.WithTimeout(context.Background(), c.opTimeout())
	defer cancel()
	found, err := c.findContainer(ctx, cfg.Name)
	if err != nil {
		return err
	}
	// 304 = already stopped: desired state reached, not a failure.
	if err := c.doJSON(ctx, http.MethodPost, "/containers/"+url.PathEscape(found.ID)+"/stop?t=10", nil, nil); err != nil {
		if isNotModifiedError(err) {
			return nil
		}
		return err
	}
	return nil
}

func (c *DockerClient) GetVMPowerState(cfg model.VMArgs) (model.PowerState, error) {
	ctx, cancel := context.WithTimeout(context.Background(), c.opTimeout())
	defer cancel()
	found, err := c.findContainer(ctx, cfg.Name)
	if err != nil {
		return model.PowerStateUnknown, err
	}
	insp, err := c.inspect(ctx, found.ID)
	if err != nil {
		return model.PowerStateUnknown, err
	}
	if insp.State.Running {
		return model.PowerStateOn, nil
	}
	return model.PowerStateOff, nil
}
