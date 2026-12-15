![Haify](docs/assets/images/favicon.svg)

# Haify

**把你普通 Linux 服务器里的硬盘变成共享存储。坏了一台机器，虚拟机、容器、共享文件和数据库自动切到另一台接着跑，不用买存储阵列。**

[English](README.md) | 简体中文 | [文档站](https://haify-project.github.io/haify/)

![Haify 架构](docs/img/architecture-cn.png)

每份数据都会实时写到不止一台服务器（底层用 Linux 内核成熟的 DRBD 9）。**存储节点不用装常驻代理**——一个轻量的 Go 控制器通过 SSH 管全局，状态存在本地 BoltDB 里；控制器自己也能故障切换，始终通过同一个浮动 IP 访问。

## 能拿它做什么

- **给虚拟机当共享存储** — 磁盘同时存在两台机器上，虚拟机热迁移几乎无感，宿主机挂了自动在另一台拉起。支持 Proxmox VE、XCP-ng、KVM、OpenStack、OpenNebula、Harvester。
- **给容器提供持久卷** — Kubernetes（CSI / Helm，含 OpenShift / MicroShift）、Nomad、Docker / Podman。支持快照、克隆、在线扩容、多 Pod 共享读写（RWX），节点断电约 30 秒重新拉起（不用等 K8s 默认 5 分钟）。
- **不断线的共享文件与块存储** — 一键导出高可用 **NFS**、**SMB**、**iSCSI**、**NVMe-oF**，以及跨端**离线同步目录**（`haify-sync`，macOS/Windows/Linux 断网也能读写，联网双向同步）。故障切换时客户端地址不变。
- **自己会切换的数据库** — PostgreSQL、MySQL/MariaDB、Redis、S3（RustFS）直接跑在复制卷上（`haify app`），出故障时数据和 IP 一起切走。
- **快照、异地备份与跨机房容灾** — LVM/ZFS 定时快照、增量备份到 S3 / SMB / WebDAV，以及可穿 NAT 的跨机房异步容灾副本，整个集群没了也能恢复。
- **普通硬盘，安全好管** — 支持 LVM、LVM-thin、ZFS、SSD 缓存、LUKS2 落盘加密、TLS 链路加密。自动识别空盘，有数据的盘不经确认绝不覆盖。
- **网页、命令行、AI 都能管** — 内置 Web 控制台（`:3376`）、CLI（`haify`）、Prometheus 监控、飞书/企微/钉钉/Slack 告警、RBAC 审计，以及给 Claude Code / ChatGPT 用的 MCP 服务（`haify-mcp`）。

## 一行命令安装

在任一台 Linux 服务器（支持 `amd64` 和 `arm64`）上以 root 运行：

```bash
curl -fsSL https://github.com/haify-project/haify/releases/latest/download/install.sh | sudo bash
```

运行后会打开一个网页安装向导：自动发现节点、识别平台和空盘、展示完整执行计划（确认前不会改任何东西），然后一键装好 DRBD、开启控制器 Self-HA、建池并对接当前平台。需要命令行或无交互安装可加 `--cli` 或参数（加 `--dry-run` 只预览不改动）。

手动安装、使用 `.deb` 包或从源码编译，请看 [部署指南](docs/deployment-guide.md) 和 [节点环境要求](docs/node-prerequisites.md)。

## 三步体验

装好之后，三条命令就能把几块空盘变成高可用共享目录：

```bash
# 1. 用三台机器的空盘 /dev/sdb 建一个存储池
haify pool create --name pool0 --nodes node1,node2,node3 --devices /dev/sdb

# 2. 建一个 10G 的双副本卷
haify resource create --name data --port 7001 --size 10G --nodes node1,node2 --pool pool0

# 3. 挂上浮动 IP 导出为高可用 NFS 共享
haify gateway nfs create --resource data --service-ip 10.0.0.200/24 --export-path /data
```

浏览器打开 `http://<控制器地址>:3376` 就能用 Web 控制台；接入 AI 助手只需一行：

```bash
claude mcp add haify -- haify-mcp --controller <控制器地址>:3374
```

## 支持的平台

| 场景 | 集成指南 |
| ---- | -------- |
| **虚拟化** | [Proxmox VE](deploy/proxmox/README.md)（带 PVE 网页管理面板与一键引导） · [XCP-ng](deploy/xcp-ng/README.md) · [KVM / libvirt](deploy/libvirt/README.md) · [OpenStack](deploy/openstack/README.md)（Cinder + Horizon） · [OpenNebula](deploy/opennebula/README.md) · [Harvester](docs/harvester.md) |
| **容器平台** | [Kubernetes CSI](deploy/k8s/README.md)（`ghcr.io/haify-project/haify-csi`） · [Helm Chart](deploy/helm/haify-csi/README.md)（`oci://ghcr.io/haify-project/charts/haify-csi`） · [Nomad](deploy/nomad/README.md) · [Docker & Podman](deploy/docker/README.md) |
| **监控与 AI** | [Prometheus & Grafana](deploy/monitoring/README.md) · [MCP 服务与 Copilot](docs/mcp.md) |

## 默认端口

| 端口 | 服务 |
| ---- | ---- |
| 3374 | gRPC（`haify`、CSI、MCP） |
| 3375 | REST API |
| 3376 | Web 控制台 |
| 9433 | Prometheus 指标 |

配置文件位于 `/etc/haify/controller.toml`（全部默认值见 [`configs/controller.toml.example`](configs/controller.toml.example)）。

## 文档

| 文档 | 内容 |
| ---- | ---- |
| [使用指南](docs/user-guide.md) | 日常操作和排障，推荐从这里开始。 |
| [性能基准实测](docs/benchmarks.md) | 本地 LVM 与 DRBD 9 同步复制真实 FIO 对比数据及复现命令。 |
| [部署指南](docs/deployment-guide.md) | 手动部署、控制器 Self-HA 和源码编译。 |
| [节点环境要求](docs/node-prerequisites.md) | 存储节点需要哪些软件包和内核模块。 |
| [MCP 与 AI 运维](docs/mcp.md) | 本地/远程 MCP、角色权限、令牌和运维手册。 |
| [从 VMware vSAN 迁移](docs/vsan-evacuation.md) | 一步步把 VMware 虚拟机搬到 Proxmox VE + Haify。 |

## 许可证

Apache License 2.0
