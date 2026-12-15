---
template: home.html
title: Storage that keeps working when a server dies
hide:
  - navigation
  - toc
---

<!-- The site renders this page from docs-site/overrides/home.html, which
     shows none of the text below; it is for reading docs/ in the repository.
     Keep the two lists in step. -->

- [Getting started](deployment-guide.md): install Haify and set up a cluster
- [User guide](user-guide.md): everyday tasks and troubleshooting
- [Benchmarks](benchmarks.md): real FIO measurements and reproducible commands
- [Server requirements](node-prerequisites.md): what each Linux node needs
- [Kubernetes (CSI)](../deploy/k8s/README.md): volumes for containers, also as a [Helm chart](../deploy/helm/haify-csi/README.md); [DRBD on Kubernetes nodes](./kubernetes-drbd.md)
- [Harvester](harvester.md): VM disks, images and snapshots
- [Nomad](../deploy/nomad/README.md): CSI plugin jobs for Nomad
- [Docker & Podman](../deploy/docker/README.md): volumes that follow containers
- [Proxmox VE](../deploy/proxmox/README.md): storage plugin, web panel and bootstrap
- [XCP-ng](../deploy/xcp-ng/README.md): replicated storage repository driver
- [KVM (libvirt)](../deploy/libvirt/README.md): VM disks under libvirt with live migration
- [OpenStack](../deploy/openstack/README.md): Cinder volumes and Horizon panel
- [OpenNebula](../deploy/opennebula/README.md): datastore and transfer drivers
- [Leaving VMware vSAN](vsan-evacuation.md): move VMware VMs to Proxmox VE on Haify
- [Monitoring](../deploy/monitoring/README.md): Prometheus metrics and Grafana dashboards
- [AI assistants (MCP)](mcp.md): operate Haify over MCP with roles and approvals
