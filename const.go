package main

import (
	"time"

	model "github.com/goharbormaster/harbormaster/pkg/plugins"
)

// Fallback defaults for the operator-editable plugin settings below
// (Settings → Drydocks). Values come from PluginConfig.Settings at
// Init; these constants apply when a setting is unset or invalid.
const (
	defaultAPIBaseURL       = "unix:///var/run/docker.sock"
	defaultOperationTimeout = 5 * time.Minute
	defaultIPLookupTimeout  = 2 * time.Minute
	defaultIPPollInterval   = 3 * time.Second
)

var ConnectionSchema = []model.ConnFieldSchema{
	{
		Key:         "baseURL",
		Hint:        "Docker daemon API endpoint, e.g. tcp://127.0.0.1:2375 (or a unix socket path).",
		Label:       "Docker API URL",
		Labels:      map[string]string{"en": "Docker API URL"},
		Type:        "text",
		Placeholder: defaultAPIBaseURL + " or http://127.0.0.1:2375",
		Default:     defaultAPIBaseURL,
		Required:    true,
	},
}

// SettingsSchema declares plugin settings editable in
// Settings → Drydocks (delivered via PluginConfig.Settings at Init).
var SettingsSchema = []model.SettingsFieldSchema{
	{
		Key:          "operationTimeoutSeconds",
		Hint:         "Per-operation API timeout in seconds (create/start/stop/delete and status polling). Raise it on slow networks.",
		Label:        "Operation timeout (seconds)",
		Labels:       map[string]string{"en": "Operation timeout (seconds)"},
		Type:         "number",
		Placeholder:  "300",
		Default:      "300",
		Description:  "Per-operation Docker API timeout (create/start/stop/delete).",
		Descriptions: map[string]string{"en": "Per-operation Docker API timeout (create/start/stop/delete)."},
	},
	{
		Key:          "ipLookupTimeoutSeconds",
		Hint:         "How long to wait for the VM IP address to appear after boot, in seconds.",
		Label:        "IP lookup timeout (seconds)",
		Labels:       map[string]string{"en": "IP lookup timeout (seconds)"},
		Type:         "number",
		Placeholder:  "120",
		Default:      "120",
		Description:  "Overall budget for GetVMIP while waiting for the container IP.",
		Descriptions: map[string]string{"en": "Overall budget for GetVMIP while waiting for the container IP."},
	},
	{
		Key:          "ipPollIntervalSeconds",
		Hint:         "Delay between IP address polls while waiting for the VM to report an address, in seconds.",
		Label:        "IP poll interval (seconds)",
		Labels:       map[string]string{"en": "IP poll interval (seconds)"},
		Type:         "number",
		Placeholder:  "3",
		Default:      "3",
		Description:  "Delay between container-inspect polls during IP lookup.",
		Descriptions: map[string]string{"en": "Delay between container-inspect polls during IP lookup."},
	},
}

// AdditionalSchema declares deployment-wide additional fields.
var AdditionalSchema = []model.AdditionalFieldSchema{
	{
		ConnFieldSchema: model.ConnFieldSchema{
			Key:         "image",
			Hint:        "Container image to run each node from (must run systemd as PID 1, e.g. a kubeadm-ready Ubuntu image).",
			Label:       "Fallback image",
			Labels:      map[string]string{"en": "Fallback image"},
			Type:        "text",
			Placeholder: "Systemd-capable image used when the deploy form sets no template",
		},
	},
	{
		ConnFieldSchema: model.ConnFieldSchema{
			Key:         "network",
			Hint:        "Docker network name to attach node containers to (create it beforehand).",
			Label:       "Network",
			Labels:      map[string]string{"en": "Network"},
			Type:        "text",
			Placeholder: "bridge (Docker network name)",
		},
	},
	{
		ConnFieldSchema: model.ConnFieldSchema{
			Key:    "systemdHost",
			Hint:   "Run node containers in systemd host mode (host cgroup namespace + /sys/fs/cgroup bind). Disable only for non-systemd images.",
			Label:  "Systemd host mode (cgroup namespace + /sys/fs/cgroup bind)",
			Labels: map[string]string{"en": "Systemd host mode (cgroup namespace + /sys/fs/cgroup bind)"},
			Type:   "checkbox",
			// Systemd containers (the only kind kubeadm nodes can
			// run in) exit immediately (255) without the host
			// cgroup namespace — default on; uncheck only for
			// images that do not run systemd.
			Default: "true",
		},
	},
	{
		ConnFieldSchema: model.ConnFieldSchema{
			Key:         "maxConcurrentVMOperations",
			Hint:        "How many VM operations this drydock may run in parallel (1 = sequential, safest on small hosts).",
			Label:       "Max concurrent VM operations",
			Labels:      map[string]string{"en": "Max concurrent VM operations"},
			Type:        "number",
			Placeholder: "1",
			Default:     "1",
		},
	},
}

// PerNodeSchema declares per-network/per-disk fields.
var PerNodeSchema = []model.PerNodeFieldSchema{
	{
		ConnFieldSchema: model.ConnFieldSchema{
			Key:         "network",
			Hint:        "Docker network name to attach node containers to (create it beforehand).",
			Label:       "Network",
			Labels:      map[string]string{"en": "Network"},
			Type:        "text",
			Placeholder: "Docker network for this node (overrides deployment network)",
		},
		Target: model.PerNodeTargetNetwork,
	},
	{
		ConnFieldSchema: model.ConnFieldSchema{
			Key:         "volume",
			Hint:        "Docker volume for this data disk (an existing named volume; empty = let Docker create one).",
			Label:       "Volume name",
			Labels:      map[string]string{"en": "Volume name"},
			Type:        "text",
			Placeholder: "Docker volume name for this data disk (optional)",
		},
		Target: model.PerNodeTargetDisk,
	},
}
