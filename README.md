![Haify](docs/assets/images/favicon.svg)

# Haify

**Turn the disks inside your Linux servers into shared storage. If a server dies, your VMs, containers, files and databases keep running on another one.**

English | [简体中文](README_cn.md) | [Documentation](https://haify-project.github.io/haify/)

![Haify architecture](docs/img/architecture-en.png)

Every write goes to more than one server (using DRBD 9 in the Linux kernel). There is no storage array to buy, and no agent to install on every machine — one small Go controller runs commands over SSH, stores its state in BoltDB, and fails over to another node if its own host dies.

## What you can do with it

- **Run VMs without a SAN** — Keep VM disks on two servers so live migration is instant and a dead host restarts VMs elsewhere. Works with Proxmox VE, XCP-ng, KVM (libvirt), OpenStack, OpenNebula and Harvester.
- **Persistent storage for containers** — Kubernetes CSI driver (manifests or Helm, plus OpenShift/MicroShift), Nomad and Docker/Podman. Snapshots, clones, online resize, ReadWriteMany shared volumes, and ~30s Pod failover instead of Kubernetes' 5 minutes.
- **File, block and offline-sync shares** — Export volumes as HA **NFS**, **SMB**, **iSCSI**, **NVMe-oF**, or a **Sync folder** (`haify-sync` for macOS, Windows and Linux with offline edits and automatic two-way sync). Clients keep the same IP across failover.
- **Self-healing databases** — Run PostgreSQL, MySQL/MariaDB, Redis or S3 (RustFS) directly on a replicated volume (`haify app`) so the app and its IP move together.
- **Snapshots, backups & a second site** — Scheduled LVM/ZFS snapshots, incremental off-cluster backups to S3/SMB/WebDAV, and async cross-site DR over a NAT-friendly tunnel.
- **Plain local disks, safely managed** — LVM, LVM-thin, ZFS, SSD cache, LUKS2 disk encryption and TLS replication. Blank disks are detected automatically; disks with data are never wiped unless you ask.
- **Manage it your way** — Built-in web UI (`:3376`), CLI (`haify`), Prometheus metrics, chat alerts (Slack/Feishu/WeCom/DingTalk/webhooks), RBAC/audit, and an MCP server (`haify-mcp`) for AI assistants.

## Install

Run on any Linux server (`amd64` or `arm64`) as root:

```bash
curl -fsSL https://github.com/haify-project/haify/releases/latest/download/install.sh | sudo bash
```

It opens a web wizard that discovers your nodes, platform and empty disks, shows the full plan before touching anything, installs DRBD and the controller with Self-HA, creates your pool and wires up your platform integration. Pass `--cli` or flags for headless installs (`--dry-run` previews without changing anything).

Prefer manual setup, `.deb` packages, or building from source? See [docs/deployment-guide.md](docs/deployment-guide.md) and [docs/node-prerequisites.md](docs/node-prerequisites.md).

## Quick tour

Once installed, three commands turn blank disks into an HA shared folder:

```bash
# 1. Pool the empty /dev/sdb across three servers
haify pool create --name pool0 --nodes node1,node2,node3 --devices /dev/sdb

# 2. Create a 10 GiB replicated volume
haify resource create --name data --port 7001 --size 10G --nodes node1,node2 --pool pool0

# 3. Export it over NFS with a floating IP
haify gateway nfs create --resource data --service-ip 10.0.0.200/24 --export-path /data
```

Open the web UI at `http://<controller>:3376`, or connect an AI assistant:

```bash
claude mcp add haify -- haify-mcp --controller <controller>:3374
```

## Integrations

| Area | Platforms |
| ---- | --------- |
| **Virtual machines** | [Proxmox VE](deploy/proxmox/README.md) (with PVE web panel & one-command bootstrap) · [XCP-ng](deploy/xcp-ng/README.md) · [KVM / libvirt](deploy/libvirt/README.md) · [OpenStack](deploy/openstack/README.md) (Cinder + Horizon) · [OpenNebula](deploy/opennebula/README.md) · [Harvester](docs/harvester.md) |
| **Containers** | [Kubernetes CSI](deploy/k8s/README.md) (`ghcr.io/haify-project/haify-csi`) · [Helm chart](deploy/helm/haify-csi/README.md) (`oci://ghcr.io/haify-project/charts/haify-csi`) · [Nomad](deploy/nomad/README.md) · [Docker & Podman](deploy/docker/README.md) |
| **Monitoring & AI** | [Prometheus & Grafana](deploy/monitoring/README.md) · [MCP server & Copilot](docs/mcp.md) |

## Ports

| Port | Service |
| ---- | ------- |
| 3374 | gRPC (`haify`, CSI, MCP) |
| 3375 | REST |
| 3376 | Web UI |
| 9433 | Prometheus |

Config file: `/etc/haify/controller.toml` (defaults in [`configs/controller.toml.example`](configs/controller.toml.example)).

## Documentation

| Guide | What it covers |
| ----- | -------------- |
| [User guide](docs/user-guide.md) | Day-to-day operations and troubleshooting. Start here. |
| [Benchmarks](docs/benchmarks.md) | Real FIO numbers (local LVM vs. DRBD 9 Protocol C) and test commands. |
| [Deployment guide](docs/deployment-guide.md) | Manual installation, Self-HA and building from source. |
| [Node prerequisites](docs/node-prerequisites.md) | Packages and kernel requirements on storage nodes. |
| [MCP & AI](docs/mcp.md) | Local/remote MCP, roles, tokens and runbooks. |
| [Leaving VMware vSAN](docs/vsan-evacuation.md) | Step-by-step migration to Proxmox VE on Haify. |

## License

Apache License 2.0
