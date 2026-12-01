# Changelog

This file documents changes to the Kubex Collector image.

**Note:** This repository contains only the source code for the Kubex Collector image. For deployment documentation, configuration, and setup instructions, please refer to the [kubex-automation-stack Helm chart](https://github.com/densify-dev/kubex-automation-stack).

Version 4 introduced significant updates, moving from the [versions 1-3 repository](https://github.com/densify-dev/Container-Optimization-Data-Forwarder) (deprecated June 30, 2024) to this repository.

Before tagging an official release, add its version, date and changes as the first `##` section (for example, `## 4.10.0 - 2027-01-01`). The workflow copies that section into the GitHub release and Helm chart changelog.

## 4.9.1 — 2026-12-01

### [GitHub release notes](https://github.com/densify-dev/container-data-collection/releases/tag/v4.9.1)

#### What's Changed
* Added support for mounting Kubex SaaS credentials secrets as volumes

**Full Changelog**: https://github.com/densify-dev/container-data-collection/compare/v4.9.0...v4.9.1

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
