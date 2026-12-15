# Benchmarks and performance

Haify puts DRBD 9 directly in the Linux kernel data path. The controller stays out of the I/O path, so read performance tracks the local backing disk and synchronous write performance tracks your backing disks plus inter-node network latency.

This page records real, reproducible `fio` measurements taken on a live 3-node cluster, along with the exact commands so you can measure your own hardware.

## Testbed

Measured on a 3-node Ubuntu 24.04.3 cluster (`orange1`, `orange2`, `orange3`) running as VMs on a single host:

| Component | Details |
| --- | --- |
| OS & kernel | Ubuntu 24.04.3 LTS, Linux `6.8.0-151-generic` (`amd64`) |
| CPU | 4 vCPU per node (`Intel Xeon E5-2450L @ 1.80 GHz`) |
| DRBD | Kernel module `9.3.0`, `drbdadm 9.33.0` |
| Storage pool | `haify_vg0` (thick LVM, 1 GiB test volume pre-filled before measurement) |
| Replication | DRBD 9 Protocol C (synchronous), 2 diskful replicas (`orange3` Primary + `orange2` Secondary) + diskless tiebreaker |
| Network RTT | `0.603 ms` avg (`0.497–0.686 ms`, `ping -c 5`) |
| Benchmark tool | `fio 3.36`, `--direct=1 --ioengine=libaio --runtime=15 --time_based` |

> **Note on shared-host VMs:** All three test nodes are VMs sharing the same underlying host storage, so synchronous writes contend on the same physical disk queue twice. Dedicated bare-metal NVMe servers on 10GbE / 25GbE (`<0.1 ms` RTT) deliver substantially higher write IOPS and sub-millisecond write latency.

## Results: Local LVM vs. Haify DRBD 9 (Protocol C)

| Workload | Local LVM IOPS / BW | Local LVM P50 / P99 | Haify DRBD 9 (Proto C) IOPS / BW | Haify DRBD 9 P50 / P99 |
| --- | --- | --- | --- | --- |
| 4K Random Read (QD=1) | 640 IOPS / 2.5 MiB/s | 0.67 ms / 11.21 ms | **2,675 IOPS / 10.4 MiB/s** | **0.26 ms / 2.41 ms** |
| 4K Random Read (QD=32) | 12,400 IOPS / 48.4 MiB/s | 1.55 ms / 14.09 ms | **18,630 IOPS / 72.8 MiB/s** | **1.45 ms / 4.18 ms** |
| 1M Sequential Read (QD=16) | 187.1 MiB/s | 90.70 ms / 135.27 ms | **484.1 MiB/s** | **33.42 ms / 61.08 ms** |
| 4K Random Write (QD=1) | 2,745 IOPS / 10.7 MiB/s | 0.19 ms / 4.49 ms | **213 IOPS / 0.8 MiB/s** | **4.18 ms / 9.90 ms** |
| 4K Random Write (QD=32) | 20,839 IOPS / 81.4 MiB/s | 1.29 ms / 4.05 ms | **4,933 IOPS / 19.3 MiB/s** | **6.19 ms / 13.70 ms** |
| 1M Sequential Write (QD=16) | 1,639.8 MiB/s | 8.59 ms / 23.20 ms | **414.7 MiB/s** | **32.11 ms / 135.27 ms** |

### What the numbers show

- **Reads stay local.** DRBD serves reads straight from the Primary node's local LVM/ZFS backing device without crossing the network. On local NVMe, read IOPS and latency remain essentially native.
- **Synchronous writes wait for the peer.** With Protocol C, a write completes only after both the Primary disk and the Secondary disk acknowledge it. At `QD=1`, latency equals local write + network RTT + remote write. At `QD=32`, DRBD pipelines concurrent writes cleanly (scaling `23×` from 213 to 4,933 IOPS on this shared-host VM lab) and sustains `414.7 MiB/s` (~3.3 Gbps) of synchronous 1M sequential writes.
- **Network matters most for Protocol C.** On production clusters, put DRBD replication on a dedicated low-latency 10GbE / 25GbE link (see `haify node set-replication-paths` in the [user guide](user-guide.md)).

## Operational timings

| Operation | Observed timing | Notes |
| --- | --- | --- |
| VM live migration pause | `< 0.1 s` | VM disk already synced on target host (Proxmox VE / KVM) |
| Kubernetes Pod failover | `~ 30 s` | `haify-csi` HA failover controller detects lost node and reschedules |
| Controller Self-HA takeover | `~ 5 s` | Floating VIP and BoltDB state promote automatically via `drbd-reactor` |

## Reproduce on your own hardware

Create a temporary 1 GiB replicated resource, pre-fill it once, and run the same `fio` profile against `/dev/drbd<minor>`:

```bash
# 1. Create a temporary 2-replica volume
haify resource create --name benchfio --port 7099 --size 1G \
  --nodes node1,node2 --pool vg0 --protocol C

# 2. On node1: promote, wait for both replicas UpToDate, and pre-fill
sudo drbdadm primary --force benchfio
sudo drbdadm status benchfio
DEV=/dev/drbd$(sudo drbdadm sh-minor benchfio)
sudo fio --name=prefill --filename="$DEV" --direct=1 --ioengine=libaio \
  --rw=write --bs=1m --iodepth=16 --size=1G

# 3. Run the 4K random & 1M sequential suite
for spec in \
  "randread_4k_qd1:randread:4k:1" \
  "randread_4k_qd32:randread:4k:32" \
  "randwrite_4k_qd1:randwrite:4k:1" \
  "randwrite_4k_qd32:randwrite:4k:32" \
  "seqread_1m_qd16:read:1m:16" \
  "seqwrite_1m_qd16:write:1m:16"; do
  IFS=: read -r name rw bs qd <<< "$spec"
  sudo fio --name="$name" --filename="$DEV" --direct=1 --ioengine=libaio \
    --rw="$rw" --bs="$bs" --iodepth="$qd" --numjobs=1 \
    --runtime=15 --time_based --group_reporting
done

# 4. Clean up
sudo drbdadm secondary benchfio
haify resource delete benchfio
```
