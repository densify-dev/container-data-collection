# Changelog

This file documents changes to the Kubex Collector image.

**Note:** This repository contains only the source code for the Kubex Collector image. For deployment documentation, configuration, and setup instructions, please refer to the [kubex-automation-stack Helm chart](https://github.com/densify-dev/helm-charts/tree/master/charts/kubex-automation-stack).

Version 4 introduced significant updates, moving from the [versions 1-3 repository](https://github.com/densify-dev/Container-Optimization-Data-Forwarder) (deprecated June 30, 2024) to this repository.

Before tagging an official release, add its version, date and changes as the first `##` section (for example, `## 4.10.0 — 2026-12-17`). The workflow copies that section into the GitHub release and Helm chart changelog.

## 4.11.0 — 2026-12-24

### [GitHub release notes](https://github.com/densify-dev/container-data-collection/releases/tag/v4.11.0)

### Added
* **Non-restarting & `singleProcessOOMKill` container exit events:** Expanded container exit collection (`events.csv`) to a 3-pass pipeline covering restarting containers (`LastTerminationState`), non-restarting and final terminations (`State.Terminated`, including unowned `Job`s with `restartPolicy: Never` and final `OnFailure` completions), and Kubernetes ≥ 1.32 `singleProcessOOMKill: true` child-process OOM kills (`IsPid1=false`) via cAdvisor `container_oom_events_total` (automatically excluded on clusters known to be below Kubernetes `1.32`), plus a per-cluster warning when container restarts occur (`kube_pod_container_status_restarts_total > 0`) without `kube_pod_container_status_last_terminated_timestamp`.

### Changed
* **Chronological event ordering:** `container/events.csv` rows are now sorted chronologically per `(ClusterName, Namespace, EntityName, EntityType, ContainerName)` (ordering non-PID-1 child OOM kills before PID 1 exits on timestamp ties).
* **Subquery interval & GMP support:** Extended PromQL scrape-interval multiplier expansion (`[*1:*1]`, `[*2:*1]`, `[*15:*1]`) to both range and step in `[range:step]` subqueries, and updated Google Managed Prometheus (`gmpQueryAdjuster`) to wrap inner `kube_*` instant selectors inside subquery `*_over_time` expressions before `max by` drops `exported_*` labels.
* **OpenShift cluster Kubernetes version source:** Matching singular `job="apiserver"` in `kubernetes_build_info` means OpenShift cluster attributes (`cluster/attributes.csv`) now report the minimum API server Kubernetes version (`ApiServers.GetMinimum()`, matching non-OpenShift clusters) rather than falling back to the maximum node version (`Nodes.GetMaximum()`), which can differ during rolling upgrades.

### Fixed
* **Container exit edge cases & deduplication:** Fixed `restartPolicy: OnFailure` scrape-miss and CrashLoopBackOff timing gaps, made all three passes resilient to failed scrapes (bridging scrape gaps without false replays or post-termination repeats) and back-to-back `Error` → `Completed` transitions, aligned Pass 1 and Pass 3 subquery reads via `last_over_time` to prevent duplicate events on unaligned range steps and collapsed `last_terminated_reason` before `last_over_time` so a previous crash's reason cannot leak into the next crash, gated Pass 3 first-scrape child OOM detection on pod start time (`< 300s`) or recent container restart (`kube_pod_container_status_last_terminated_timestamp < 600s`, covering kubelet's 5m max `CrashLoopBackOff`) and clamped per-step counts to `100`, preserved terminal `phase="Failed"` exits shortly after restarts, narrowed Pass 1 OOM duplicate suppression so earlier child OOM kills and non-OOM `SIGKILL` (`137`) exits do not suppress child OOM events, handled worker-node clock skew in timestamp/count decoding, avoided OpenShift-absent metrics (`kube_pod_completion_time`, `kube_pod_created`-only, `kube_pod_container_status_terminated`-only), fixed singular OpenShift `job="apiserver"` Kubernetes version detection, and ensured a child OOM kill followed by a clean PID 1 exit (`0`)—or a non-`137` PID 1 exit on a restarting container (`LastTerminationState`)—emits two separate events (`137,false` and `<exitCode>,true`) while still suppressing group/PID-1 OOM duplicates. (For non-restarting `State.Terminated` failures, `kube-state-metrics` exposes no numeric exit code, so `reason="OOMKilled"` with pod `phase="Failed"` is reported as `137,true`.)

### Removed
* **Legacy `kube-state-metrics` restart fallback:** Dropped the fallback container restart event query for `kube-state-metrics < v2.12.0` or custom `--metric-allowlist` configurations that omit `kube_pod_container_status_last_terminated_timestamp` (affected clusters now log a warning when restarts are present without `kube_pod_container_status_last_terminated_timestamp`).
* **Pre-1.28 hidden OOM-kill collection:** Dropped hidden OOM-kill collection on EOL Kubernetes `< 1.28`; `container_oom_events_total` is now queried only on clusters not known to be below Kubernetes `1.32` (`singleProcessOOMKill`).

## 4.10.0 — 2026-12-17

### [GitHub release notes](https://github.com/densify-dev/container-data-collection/releases/tag/v4.10.0)

### Changed
* Group and cluster CPU utilization now calculates core-weighted utilization across reporting nodes instead of an unweighted average across nodes.
* DaemonSet `CurrentSize` now prefers scheduled pod count (`kube_daemonset_status_current_number_scheduled`) with per-DaemonSet fallback to available pods (`kube_daemonset_status_number_available`), preserving valid zero counts.
* Removed multi-interval collection (`collection.history` is now ignored with a warning when set above 1); each run collects a single configured interval.
* Node, node-group, and cluster network metrics (`net_*` and `node_network_speed_bytes`) now exclude loopback (`lo`), VLAN sub-interfaces, OVS external bridges (`br-ex`, `breth0`), and internal CNI virtual interfaces (Calico, Flannel, Cilium, AWS VPC CNI pod veths, GKE `gke*` and Azure internal links, and OVN-Kubernetes pod veths/internal devices) while retaining node-boundary uplinks; bonded/teamed master interfaces are excluded from traffic sums while retained for link speed.
* Node and node-group `NodeLabels` now strip known Prometheus scrape labels (`job`, `instance`, `namespace`, `endpoint`, `service`, `pod`, `container`, `prometheus`, `prometheus_replica`, `__name__`) while preserving Kubernetes node labels and node info/role metadata.
* Standardized node `GpuMemoryTotal` to report node-wide GPU memory capacity across both GFD label and DCGM fallback paths (avoiding MIG double-counting), inferred `GpuTotal` and per-GPU `GpuReplicas` from node GPU capacity (with allocatable fallback), and recognized GKE MIG `cloud.google.com/gke-gpu-partition-size` labels.

### Fixed
* **HPA & logging:** Fixed orphan HPA CSV column alignment so `hpa/hpa_extra_attributes.csv` is accepted by the forwarder, populated actual scale target metrics for orphan HPAs instead of `-1` placeholders, deduplicated repeated/stale HPA target metrics, and logged per-cluster PromQL errors with metric names in workload queries instead of silently dropping files.
* **GPU metrics:** Fixed multi-GPU node-group and container GPU-equivalent utilization join failures, aggregated multi-GPU container metrics (utilization, memory, power) per container before owner aggregation across both DCGM and Kubex GPU exporter paths, routed container GPU workloads per cluster in mixed-exporter Prometheus setups, stopped multiplying node/group GPU-equivalent utilization by time-slicing replicas or MIG slices, preserved the `node` label for Kubex GPU sharing strategy lookups, stopped blending DCGM and Kubex container `GpuMemoryTotal` per pod, and fixed GKE GPU nodes without time-sharing reporting `0` for `GpuReplicas`.
* **Containers, Jobs & Deployments:** Merged container request/limit series across pod replacements and rollouts instead of stopping at the first pod, fixed container `PowerState` so finished peers and mid-window container restarts no longer overwrite running containers, restored `CurrentSize` for active parallel Jobs, eliminated rolling-update `CurrentSize` dips for Deployments via `kube_deployment_spec_replicas` (with ReplicaSet fallback), and fixed legacy `kube-state-metrics` memory requests being written to `cpu_request.csv`.
* **Duplicate scrapes & quotas:** Deduplicated `kube-state-metrics` and exporter series across container requests/limits/restarts/power state, `current_size`, HPA workloads, node/group/cluster CPU, memory, disk, network, and reservation denominators, node-group capacity, and quota usage series; deduplicated CPU/memory quota aliases using the tightest active hard limit (skipping expired aliases) and updated `rq` and `crq` pod quotas to prefer `pods` with fallback to `count/pods`.
* **Nodes & node groups:** Fixed node/group CPU and memory utilization queries in pod-IP scrape mode and decoupled cAdvisor working-set queries from node-exporter pod-IP mapping (stripping `:port` on `instance` fallback), fixed reclaimable memory subtraction in multi-cluster configurations, populated `OsName`, `HwModel`, and `NodeLabels` for role-based and OpenShift node groups, fixed substring node-name deduplication and 2-entry `role_list` exclusions (including whitespace trimming in `role_list`), disambiguated colliding node-group names with deterministic label ordering, deduplicated node taints, prevented cluster-label injection from corrupting quoted OpenShift MachineSet regex quantifiers, and rounded CPU millicores instead of truncating floating-point values.

### Security
* Updated Go to `1.27.5` and updated Go module dependencies (including `golang.org/x/net`, `golang.org/x/sys`, `golang.org/x/text`, `golang.org/x/exp`, `github.com/golang-jwt/jwt/v5`, `github.com/aws/aws-sdk-go-v2/*`, and `github.com/spf13/afero`) to address CVEs.

## 4.9.1 — 2026-12-01

### [GitHub release notes](https://github.com/densify-dev/container-data-collection/releases/tag/v4.9.1)

### Added
* Support for mounting Kubex SaaS credentials secrets as volumes

## 4.9.0 — 2026-11-25

### [GitHub release notes](https://github.com/densify-dev/container-data-collection/releases/tag/v4.9.0)

#### What's Changed
* Added support for Openshift's `DeploymentConfig` config + metrics by @tsipo in https://github.com/densify-dev/container-data-collection/pull/20
* Improved other second-level owners current size metrics


**Full Changelog**: https://github.com/densify-dev/container-data-collection/compare/v4.8.2...v4.9.0

## 4.8.2 — 2026-11-19

### [GitHub release notes](https://github.com/densify-dev/container-data-collection/releases/tag/v4.8.2)

#### What's Changed
* Open helm-charts PR with the new image tag after an official release by @gasarekubex in https://github.com/densify-dev/container-data-collection/pull/21
* Fix DCGM queries by @tsipo in https://github.com/densify-dev/container-data-collection/pull/22

**Full Changelog**: https://github.com/densify-dev/container-data-collection/compare/v4.8.1...v4.8.2

## 4.8.1 — 2026-10-22

### [GitHub release notes](https://github.com/densify-dev/container-data-collection/releases/tag/v4.8.1)

#### What's Changed
* fix legacy label scheme by @tsipo in https://github.com/densify-dev/container-data-collection/pull/19


**Full Changelog**: https://github.com/densify-dev/container-data-collection/compare/v4.8.0...v4.8.1

## 4.8.0 — 2026-10-21

### [GitHub release notes](https://github.com/densify-dev/container-data-collection/releases/tag/v4.8.0)

#### What's Changed
* Added JVM metrics by @tsipo in https://github.com/densify-dev/container-data-collection/pull/15

**Full Changelog**: https://github.com/densify-dev/container-data-collection/compare/v4.7.6...v4.8.0

## 4.7.6 — 2026-10-19

### [GitHub release notes](https://github.com/densify-dev/container-data-collection/releases/tag/v4.7.6)

#### What's Changed
* PD-60847: map exported_ labels for GPU workload queries by @gasarekubex in https://github.com/densify-dev/container-data-collection/pull/17
* fix queries according to e2e testing by @tsipo in https://github.com/densify-dev/container-data-collection/pull/18

**Full Changelog**: https://github.com/densify-dev/container-data-collection/compare/v4.7.4...v4.7.6

## 4.7.4 — 2026-10-19

### [GitHub release notes](https://github.com/densify-dev/container-data-collection/releases/tag/v4.7.4)

#### What's Changed
* fix chart link in docs by @tsipo in https://github.com/densify-dev/container-data-collection/pull/14
* Fix/node queries by @tsipo in https://github.com/densify-dev/container-data-collection/pull/16

**Full Changelog**: https://github.com/densify-dev/container-data-collection/compare/v4.7.3...v4.7.4

## 4.7.3 — 2026-08-18

### [GitHub release notes](https://github.com/densify-dev/container-data-collection/releases/tag/v4.7.3)

#### What's Changed
* Remove deployment documentation - now in kubex-automation-stack by @pgarousi in https://github.com/densify-dev/container-data-collection/pull/11
* Feat/custom container metrics by @tsipo in https://github.com/densify-dev/container-data-collection/pull/12
* fix deps for vulns by @tsipo in https://github.com/densify-dev/container-data-collection/pull/13

**Full Changelog**: https://github.com/densify-dev/container-data-collection/compare/v4.7.0...v4.7.3

## 4.7.0 — 2026-07-21

### [GitHub release notes](https://github.com/densify-dev/container-data-collection/releases/tag/v4.7.0)

#### What's Changed
* Feat/container metrics by @tsipo in https://github.com/densify-dev/container-data-collection/pull/9


**Full Changelog**: https://github.com/densify-dev/container-data-collection/compare/v4.6.0...v4.7.0

## 4.6.0 — 2026-06-11

### [GitHub release notes](https://github.com/densify-dev/container-data-collection/releases/tag/v4.6.0)

#### What's Changed
* added runtime detection, fixed memory ws query by @tsipo in https://github.com/densify-dev/container-data-collection/pull/6
* Feat/init containers by @tsipo in https://github.com/densify-dev/container-data-collection/pull/7
* Feat/init containers by @tsipo in https://github.com/densify-dev/container-data-collection/pull/8


**Full Changelog**: https://github.com/densify-dev/container-data-collection/compare/v4.5.0...v4.6.0

## 4.5.0 — 2026-05-20

### [GitHub release notes](https://github.com/densify-dev/container-data-collection/releases/tag/v4.5.0)

#### What's Changed
* Feature/gpu exporter metrics by @tsipo in https://github.com/densify-dev/container-data-collection/pull/3
* Feature/gpu exporter metrics by @tsipo in https://github.com/densify-dev/container-data-collection/pull/4
* Chore/go1.26 by @tsipo in https://github.com/densify-dev/container-data-collection/pull/5


**Full Changelog**: https://github.com/densify-dev/container-data-collection/compare/v4.4.0...v4.5.0

## 4.4.0 — 2026-03-23

### [GitHub release notes](https://github.com/densify-dev/container-data-collection/releases/tag/v4.4.0)

#### What's Changed
* Ephemeral storage metrics (opt-in)
* Node groups by (in this order): labels, Openshift machine sets, node roles
* Gpu exporter experimental metrics (opt-in)

**Full Changelog**: https://github.com/densify-dev/container-data-collection/compare/v4.3.0...v4.4.0

## 4.3.0 — 2025-11-28

### [GitHub release notes](https://github.com/densify-dev/container-data-collection/releases/tag/v4.3.0)

**Full Changelog**: https://github.com/densify-dev/container-data-collection/compare/v4.2.8...v4.3.0

## 4.2.8 — 2025-07-30

### [GitHub release notes](https://github.com/densify-dev/container-data-collection/releases/tag/v4.2.8)

**Full Changelog**: https://github.com/densify-dev/container-data-collection/compare/v4.2.5...v4.2.8

## 4.2.5 — 2025-07-22

### [GitHub release notes](https://github.com/densify-dev/container-data-collection/releases/tag/v4.2.5)

- arm64 image build

**Full Changelog**: https://github.com/densify-dev/container-data-collection/compare/v4.2.2...v4.2.5

## 4.2.2 — 2025-06-16

### [GitHub release notes](https://github.com/densify-dev/container-data-collection/releases/tag/v4.2.2)

- More GPU metrics for container, node and node group
- HPA custom non-standard target metric names/values

**Full Changelog**: https://github.com/densify-dev/container-data-collection/compare/v4.2.1...v4.2.2

## 4.2.1 — 2025-05-29

### [GitHub release notes](https://github.com/densify-dev/container-data-collection/releases/tag/v4.2.1)

- Go 1.24
- Updated dependencies

**Full Changelog**: https://github.com/densify-dev/container-data-collection/compare/v4.2.0...v4.2.1

## 4.2.0 — 2025-05-15

### [GitHub release notes](https://github.com/densify-dev/container-data-collection/releases/tag/v4.2.0)

- Collection of Nvidia GPU metrics
- Collection of data for HPA based on multiple metrics

**Full Changelog**: https://github.com/densify-dev/container-data-collection/compare/v4.1.3...v4.2.0

## 4.1.3 — 2025-04-01

### [GitHub release notes](https://github.com/densify-dev/container-data-collection/releases/tag/v4.1.3)

**Full Changelog**: https://github.com/densify-dev/container-data-collection/compare/v4.1.2...v4.1.3

## 4.1.2 — 2025-03-13

### [GitHub release notes](https://github.com/densify-dev/container-data-collection/releases/tag/v4.1.2)

Added:

- HPA target metrics collection
- Node taints collection
- Node memory metrics
- OKE cluster support
- Karpenter node groups support
- Unique node names for clusters where the node name depends on IPv4 address (EKS, OKE) and thus may be recycled
- Various fixes

**Full Changelog**: https://github.com/densify-dev/container-data-collection/compare/v4.1.1...v4.1.2

## 4.1.1 — 2024-11-28

### [GitHub release notes](https://github.com/densify-dev/container-data-collection/releases/tag/v4.1.1)

Filter terminated containers (of Jobs, CronJobs etc.) from various container, node, node group and cluster metrics.

**Full Changelog**: https://github.com/densify-dev/container-data-collection/compare/v4.1.0...v4.1.1

## 4.1.0 — 2024-09-19

### [GitHub release notes](https://github.com/densify-dev/container-data-collection/releases/tag/v4.1.0)

**New container metrics**
- Max CPU throttling percent
- Avg CPU throttling percent
- Sum CPU throttling seconds
- CPU limit (was available as an attribute)
- Memory limit (was available as an attribute)
- CPU request (was available as an attribute)
- Memory request (was available as an attribute)

**New container events**
- Process exit: timestamp, exit code and is pid 1 (true/false flag)

**New node metrics**
- OOM kill event count
- CPU throttling event count
- CPU limit
- Memory limit
- CPU request
- Memory request
- CPU reservation percent
- Memory reservation percent
- Pod count

**New node attributes**
- Provider Id
- K8s version (kubelet)

**New cluster attributes**
- K8s version (API servers)

**Other**
Configuration and metrics for 2nd-degree pod ownership by CRDs:
- CRD-ReplicaSet-Pod
- CRD-Job-Pod

## 4.0.0 — 2024-05-28

### [GitHub release notes](https://github.com/densify-dev/container-data-collection/releases/tag/v4.0.0)

Official 4.0.0 release. See details [here](https://github.com/densify-dev/container-data-collection/blob/main/v4.md)

* Documentation and examples updates
* Full list of changes and bug fixes - see [here](./v4.md)
* Corresponds to image tag `densify/container-optimization-data-forwarder:4`
