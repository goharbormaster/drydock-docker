package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	model "github.com/goharbormaster/harbormaster/pkg/plugins"
)

// fakeDocker is a minimal in-memory Docker Engine API.
type fakeDocker struct {
	mu         sync.Mutex
	containers map[string]*fakeContainer
	volumes    map[string]bool
	images     map[string]bool
	pulled     map[string]bool
	pullFails  bool
	nextIP     int
	creates    int
	lastCreate map[string]any
}

type fakeContainer struct {
	id         string
	name       string
	running    bool
	ip         string
	network    string
	hostConfig map[string]any
}

func newFakeDocker() *fakeDocker {
	return &fakeDocker{containers: map[string]*fakeContainer{}, volumes: map[string]bool{}, images: map[string]bool{}, pulled: map[string]bool{}, nextIP: 2}
}

func (f *fakeDocker) handler() http.Handler {
	writeJSON := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		path := r.URL.Path
		switch {
		case path == "/images/create" && r.Method == http.MethodPost:
			fromImage := r.URL.Query().Get("fromImage")
			tag := r.URL.Query().Get("tag")
			ref := fromImage
			if tag != "" {
				ref = fromImage + ":" + tag
			}
			w.Header().Set("Content-Type", "application/json")
			if f.pullFails {
				_, _ = w.Write([]byte("{\"error\":\"pull access denied\"}\n"))
				return
			}
			f.images[ref] = true
			f.pulled[ref] = true
			_, _ = w.Write([]byte("{\"status\":\"Pulling from library/test\"}\n{\"status\":\"Download complete\"}\n"))
		case path == "/images/json" && r.Method == http.MethodGet:
			var list []map[string]any
			for ref := range f.images {
				list = append(list, map[string]any{"RepoTags": []string{ref}})
			}
			writeJSON(w, list)
		case strings.HasPrefix(path, "/images/") && strings.HasSuffix(path, "/json"):
			ref := strings.TrimSuffix(strings.TrimPrefix(path, "/images/"), "/json")
			if unescaped, uerr := url.PathUnescape(ref); uerr == nil {
				ref = unescaped
			}
			if f.images[ref] {
				writeJSON(w, map[string]any{"Id": "sha256:fake"})
			} else {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"message":"No such image: ` + ref + `"}`))
			}
		case path == "/containers/json":
			var list []map[string]any
			for _, c := range f.containers {
				state := "exited"
				if c.running {
					state = "running"
				}
				list = append(list, map[string]any{"Id": c.id, "Names": []string{"/" + c.name}, "State": state})
			}
			writeJSON(w, list)
		case path == "/containers/create" && r.Method == http.MethodPost:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.lastCreate = body
			if img, _ := body["Image"].(string); !f.images[img] {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"message":"No such image: ` + img + `"}`))
				return
			}
			name := r.URL.Query().Get("name")
			id := "cid-" + name
			hc, _ := body["HostConfig"].(map[string]any)
			network, _ := hc["NetworkMode"].(string)
			if network == "" {
				network = "bridge"
			}
			f.containers[id] = &fakeContainer{id: id, name: name, network: network, ip: fmt.Sprintf("172.17.0.%d", f.nextIP), hostConfig: hc}
			f.creates++
			f.nextIP++
			writeJSON(w, map[string]any{"Id": id, "Warnings": nil})
		case path == "/volumes/create" && r.Method == http.MethodPost:
			var body struct {
				Name string `json:"Name"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.volumes[body.Name] = true
			writeJSON(w, map[string]any{"Name": body.Name})
		case path == "/volumes" && r.Method == http.MethodGet:
			var vols []map[string]any
			for name := range f.volumes {
				vols = append(vols, map[string]any{"Name": name})
			}
			writeJSON(w, map[string]any{"Volumes": vols})
		case strings.HasPrefix(path, "/containers/"):
			parts := strings.Split(strings.Trim(path, "/"), "/")
			id := parts[1]
			c := f.containers[id]
			if c == nil {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"message":"No such container"}`))
				return
			}
			switch {
			case len(parts) == 3 && parts[2] == "start":
				if c.running {
					// Real Docker: 304 when already running.
					w.WriteHeader(http.StatusNotModified)
				} else {
					c.running = true
					w.WriteHeader(http.StatusNoContent)
				}
			case len(parts) == 3 && parts[2] == "stop":
				if !c.running {
					// Real Docker: 304 when already stopped.
					w.WriteHeader(http.StatusNotModified)
				} else {
					c.running = false
					w.WriteHeader(http.StatusNoContent)
				}
			case len(parts) == 3 && parts[2] == "json":
				hc := c.hostConfig
				if hc == nil {
					hc = map[string]any{}
				}
				writeJSON(w, map[string]any{
					"Id": c.id, "Name": "/" + c.name,
					"State":      map[string]any{"Running": c.running},
					"HostConfig": hc,
					"NetworkSettings": map[string]any{"Networks": map[string]any{
						c.network: map[string]any{"IPAddress": c.ip},
					}},
				})
			case len(parts) == 2 && r.Method == http.MethodDelete:
				delete(f.containers, id)
				w.WriteHeader(http.StatusNoContent)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		case strings.HasPrefix(path, "/volumes/"):
			name := strings.TrimPrefix(path, "/volumes/")
			delete(f.volumes, name)
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
}

func TestDockerCreateIPPowerDelete(t *testing.T) {
	fake := newFakeDocker()
	ts := httptest.NewServer(fake.handler())
	defer ts.Close()

	c := &DockerClient{}
	if err := c.Init(model.PluginConfig{Conn: map[string]string{"baseURL": ts.URL}}); err != nil {
		t.Fatal(err)
	}
	c.ipPollInterval = time.Millisecond

	create := model.CreateVMArgs{
		VMArgs:   model.VMArgs{ClusterName: "demo", Name: "demo-worker-01"},
		CPU:      2,
		RAM:      2048,
		Template: "geerlingguy/docker-ubuntu2404-ansible:latest",
		Disks:    []model.Disk{{SizeGB: 20}, {SizeGB: 10}},
		Networks: []model.Network{{NetworkConfig: map[string]string{"network": "prodnet"}}},
	}
	if err := c.CreateVM(create); err != nil {
		t.Fatal(err)
	}
	if !fake.pulled["geerlingguy/docker-ubuntu2404-ansible:latest"] {
		t.Fatalf("missing image was not pulled, pulled = %v", fake.pulled)
	}
	hc, _ := fake.lastCreate["HostConfig"].(map[string]any)
	if hc["Privileged"] != true {
		t.Fatalf("container must be privileged, HostConfig=%v", hc)
	}
	if hc["NetworkMode"] != "prodnet" {
		t.Fatalf("NetworkMode = %v, want prodnet", hc["NetworkMode"])
	}
	if hc["CgroupnsMode"] != "host" {
		t.Fatalf("CgroupnsMode = %v, want host (systemd host mode default)", hc["CgroupnsMode"])
	}
	binds, _ := hc["Binds"].([]any)
	joined := fmt.Sprint(binds)
	if !strings.Contains(joined, ":/mnt/data1") {
		t.Fatalf("Binds = %v, want the data volume bind", binds)
	}
	if !strings.Contains(joined, "/sys/fs/cgroup:/sys/fs/cgroup") {
		t.Fatalf("Binds = %v, want the host cgroup bind", binds)
	}

	ip, err := c.GetVMIP(create.VMArgs)
	if err != nil || ip != "172.17.0.2" {
		t.Fatalf("GetVMIP = %q, %v", ip, err)
	}
	if st, _ := c.GetVMPowerState(create.VMArgs); st != model.PowerStateOn {
		t.Fatalf("power = %q, want on", st)
	}
	if err := c.StopVM(create.VMArgs); err != nil {
		t.Fatal(err)
	}
	if st, _ := c.GetVMPowerState(create.VMArgs); st != model.PowerStateOff {
		t.Fatalf("after stop power = %q, want off", st)
	}
	// Double stop/start hit Docker's HTTP 304 (already in the desired
	// state); that must be success, not an error.
	if err := c.StopVM(create.VMArgs); err != nil {
		t.Fatalf("second StopVM (304) must succeed: %v", err)
	}
	if err := c.StartVM(create.VMArgs); err != nil {
		t.Fatal(err)
	}
	if err := c.StartVM(create.VMArgs); err != nil {
		t.Fatalf("second StartVM (304) must succeed: %v", err)
	}
	// Resuming via CreateVM on the already-running container also
	// hits the 304 start path and must succeed (the reported bug).
	if err := c.CreateVM(create); err != nil {
		t.Fatalf("CreateVM resume of running container (304) must succeed: %v", err)
	}
	if err := c.DeleteVM(model.DeleteVMArgs{VMArgs: create.VMArgs}); err != nil {
		t.Fatal(err)
	}
	if len(fake.volumes) != 0 {
		t.Fatalf("volumes left after delete: %v", fake.volumes)
	}
	if _, err := c.GetVMIP(create.VMArgs); err == nil {
		t.Fatal("GetVMIP after delete must fail")
	}
}

func TestDockerImageAlreadyPresentSkipsPull(t *testing.T) {
	fake := newFakeDocker()
	fake.images["sramz/debian-systemd-ssh:latest"] = true
	ts := httptest.NewServer(fake.handler())
	defer ts.Close()

	c := &DockerClient{}
	if err := c.Init(model.PluginConfig{Conn: map[string]string{"baseURL": ts.URL}}); err != nil {
		t.Fatal(err)
	}
	create := model.CreateVMArgs{
		VMArgs:   model.VMArgs{ClusterName: "test", Name: "test-control-plane-01.k8s.local"},
		CPU:      2,
		RAM:      2048,
		Template: "sramz/debian-systemd-ssh:latest",
	}
	if err := c.CreateVM(create); err != nil {
		t.Fatal(err)
	}
	if len(fake.pulled) != 0 {
		t.Fatalf("image already present must not be pulled, pulled = %v", fake.pulled)
	}
}

func TestDockerSystemdHostDisabledSkipsCgroupSetup(t *testing.T) {
	fake := newFakeDocker()
	ts := httptest.NewServer(fake.handler())
	defer ts.Close()

	c := &DockerClient{}
	if err := c.Init(model.PluginConfig{
		Conn:       map[string]string{"baseURL": ts.URL},
		Additional: map[string]string{"systemdHost": "false"},
	}); err != nil {
		t.Fatal(err)
	}
	create := model.CreateVMArgs{
		VMArgs:   model.VMArgs{ClusterName: "demo", Name: "demo-worker-02"},
		CPU:      1,
		RAM:      1024,
		Template: "sramz/debian-systemd-ssh:latest",
	}
	if err := c.CreateVM(create); err != nil {
		t.Fatal(err)
	}
	hc, _ := fake.lastCreate["HostConfig"].(map[string]any)
	if _, ok := hc["CgroupnsMode"]; ok {
		t.Fatalf("CgroupnsMode must be unset with systemdHost=false, HostConfig=%v", hc)
	}
	if binds := fmt.Sprint(hc["Binds"]); strings.Contains(binds, "/sys/fs/cgroup") {
		t.Fatalf("Binds = %v, must not contain the cgroup bind", binds)
	}
	// Still privileged (kubeadm in a container needs it regardless).
	if hc["Privileged"] != true {
		t.Fatalf("Privileged = %v, want true", hc["Privileged"])
	}
}

func TestDockerRecreatesContainerWithoutSystemdHost(t *testing.T) {
	fake := newFakeDocker()
	fake.images["sramz/debian-systemd-ssh:latest"] = true
	ts := httptest.NewServer(fake.handler())
	defer ts.Close()

	// First create with systemd host mode off (the old broken setup).
	off := &DockerClient{}
	if err := off.Init(model.PluginConfig{
		Conn:       map[string]string{"baseURL": ts.URL},
		Additional: map[string]string{"systemdHost": "false"},
	}); err != nil {
		t.Fatal(err)
	}
	create := model.CreateVMArgs{
		VMArgs:   model.VMArgs{ClusterName: "test", Name: "test-control-plane-01.k8s.local"},
		CPU:      2,
		RAM:      2048,
		Template: "sramz/debian-systemd-ssh:latest",
	}
	if err := off.CreateVM(create); err != nil {
		t.Fatal(err)
	}
	if fake.creates != 1 {
		t.Fatalf("creates = %d, want 1", fake.creates)
	}

	// Redeploy with host mode on (default) and force=false: the
	// mismatched container must be recreated, not resumed.
	on := &DockerClient{}
	if err := on.Init(model.PluginConfig{Conn: map[string]string{"baseURL": ts.URL}}); err != nil {
		t.Fatal(err)
	}
	if err := on.CreateVM(create); err != nil {
		t.Fatal(err)
	}
	if fake.creates != 2 {
		t.Fatalf("creates = %d, want 2 (mismatched container recreated)", fake.creates)
	}
	hc, _ := fake.lastCreate["HostConfig"].(map[string]any)
	if hc["CgroupnsMode"] != "host" {
		t.Fatalf("recreated container CgroupnsMode = %v, want host", hc["CgroupnsMode"])
	}

	// Redeploy again with matching setup: resume, no recreate.
	if err := on.CreateVM(create); err != nil {
		t.Fatal(err)
	}
	if fake.creates != 2 {
		t.Fatalf("creates = %d, want 2 (matching container resumed)", fake.creates)
	}
}

func TestDockerPullFailurePropagates(t *testing.T) {
	fake := newFakeDocker()
	fake.pullFails = true
	ts := httptest.NewServer(fake.handler())
	defer ts.Close()

	c := &DockerClient{}
	if err := c.Init(model.PluginConfig{Conn: map[string]string{"baseURL": ts.URL}}); err != nil {
		t.Fatal(err)
	}
	err := c.CreateVM(model.CreateVMArgs{
		VMArgs:   model.VMArgs{ClusterName: "demo", Name: "demo-worker-01"},
		CPU:      1,
		RAM:      1024,
		Template: "missing/image:latest",
	})
	if err == nil || !strings.Contains(err.Error(), "pull access denied") {
		t.Fatalf("CreateVM err = %v, want pull access denied", err)
	}
}
