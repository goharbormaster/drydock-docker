# Docker Drydock (dind)

<a href="#contributors"><img src="https://img.shields.io/badge/all_contributors-0-orange.svg?style=flat-square" alt="All Contributors"></a>

Provisions Kubernetes nodes as **privileged containers** via the Docker Engine API — Docker-in-Docker style nodes for demos, CI, and contributor testing. **Not for production**: containers share the host kernel and need privileged mode for systemd/kubeadm to work at all.

The deploy form's **template** is the container image (a systemd-capable Ubuntu image, e.g. `geerlingguy/docker-ubuntu2404-ansible:latest` or your own build with systemd + SSH + containerd). Containers are created privileged on the configured bridge network with CPU/memory limits; extra disks become named Docker volumes mounted at `/mnt/data<N>`.

## Installation via HarborMaster CLI

Install this drydock into HarborMaster from its GitHub release
(SHA-256-verified) with one command:

```bash
harbormaster drydock install goharbormaster/drydock-docker
# or by bare name via the plugin index (latest release):
harbormaster drydock install docker
```

Requires the `drydocks:manage` permission on the HarborMaster server.
Afterwards the plugin appears in the Drydocks view with its connection
settings. Building from source is covered below.

## Prerequisites

1. A reachable Docker daemon (local socket or TCP).
2. A systemd-capable image with SSH for the provision user. The container must run systemd as PID 1 (the image's default entrypoint usually does — do not override the command).
3. The image pulled by the daemon — a missing image is pulled automatically at create time.

## Connection fields

| Field | Required | Description |
|---|---|---|
| `baseURL` | yes (defaulted) | `unix:///var/run/docker.hdpck` (default) or `http://127.0.0.1:2375` |

There is no auth in the Docker API itself — anyone reaching the endpoint controls the daemon. Prefer the local socket or a loopback/private endpoint.

## Additional fields

| Field | Default | Description |
|---|---|---|
| `image` | — | Fallback image when the deploy form sets no template |
| `network` | `bridge` | Docker network for containers |
| `systemdHost` (checkbox) | `true` | Systemd host mode: creates containers with `--privileged --cgroupns=host -v /sys/fs/cgroup:/sys/fs/cgroup`. Systemd containers otherwise exit immediately (255). Uncheck only for images that do not run systemd |
| `maxConcurrentVMOperations` | `1` | Host-level cap on parallel VM operations |

Per-node fields: `network` (per-node network override) and `volume` (explicit Docker volume name for a data disk).

## Plugin settings (Settings → Drydocks)

`operationTimeoutSeconds` (300), `ipLookupTimeoutSeconds` (120), `ipPollIntervalSeconds` (3).

## Behavior & limitations

- **CreateVM** ensures the image exists first — when it is not present locally it pulls it (`POST /images/create`, progress streamed; a create-time “No such image” also triggers a pull + one retry) — then creates + starts the privileged container with hostname = node name, CPU (`NanoCPUs`) and memory limits from the deploy form. With **Systemd host mode** on (default), the container also gets `CgroupnsMode: host` and the `/sys/fs/cgroup:/sys/fs/cgroup` bind — the setup systemd images (e.g. `sramz/debian-systemd-ssh`) require to stay up instead of exiting with code 255. Note cgroup namespace/privileged are create-time settings: toggling the checkbox applies to newly created containers — and because merely resuming a container created with the wrong mode would keep failing (exit 255), CreateVM inspects an existing container and recreates it automatically when its systemd host setup differs from the configured checkbox, even without `force`. Re-running without `force` resumes (starts) the existing container; `force` force-removes and recreates. Docker’s HTTP 304 on start/stop (“already running/stopped”) is treated as success, not an error.
- **GetVMIP** returns the container IP on the configured network from inspect data, polling until present.
- **Disks:** disk 0 is the container's writable layer (its size request is ignored — the host filesystem decides); further disks are named volumes (`<node>-data-<i>` unless overridden) mounted at `/mnt/data<N>`, deleted with the node.
- **Networking:** nodes land on one Docker bridge; node-to-node traffic, the control-plane VIP (kube-vip), and port exposure (SSH/kubelet are not published to the host) all happen inside that network. Size the bridge accordingly.
- **DeleteVM** force-removes the container and its data volumes.

## Build & install

Built by `cmd/tools/buildplugins` into `plugins/drydocks/<os>/<arch>/docker.hdp` (+ this README as `docker.md`) like every plugin, or upload the binary in the Drydocks view / `harbormaster drydock install`. The plugin process must reach the API endpoint (socket permissions / network route).


## Contributors

<!-- ALL-CONTRIBUTORS-LIST:START - Do not remove or modify this section -->
<!-- prettier-ignore-start -->
<!-- markdownlint-disable -->
<!-- markdownlint-restore -->
<!-- prettier-ignore-end -->

<!-- ALL-CONTRIBUTORS-LIST:END -->

This project follows the [all-contributors](https://github.com/all-contributors/all-contributors) specification. Contributions of any kind welcome!
