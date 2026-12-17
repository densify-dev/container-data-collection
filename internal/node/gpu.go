package node

import (
	"github.com/densify-dev/container-data-collection/internal/common"
	"strings"
)

const (
	gpuTotalMetric = "gpuTotal"
	// GKE consts
	cloud       = "cloud"
	google      = "google"
	gke         = "gke"
	accelerator = "accelerator"
	shared      = "shared"
	clients     = "clients"
	per         = "per"
	partition   = "partition"
	migSingle   = "single"
	// Nvidia consts
	nvidiaPciVendorId = "pci_10de"
	present           = "present"
	product           = "product"
	mig               = "mig"
	capable           = "capable"
	vgpu              = "v" + common.Gpu
	// shared consts
	mps      = "mps"
	sharing  = "sharing"
	strategy = "strategy"
)

var (
	labelNvidiaComponents    = []string{common.Label, common.Nvidia, common.Com}
	labelNvidiaGpuComponents = appendGpu(labelNvidiaComponents)
	labelGkeComponents       = []string{common.Label, cloud, google, common.Com, gke}
	labelGkeGpuComponents    = appendGpu(labelGkeComponents)
	prefixComponents         = map[string]map[bool][]string{
		common.Nvidia: {
			false: labelNvidiaComponents,
			true:  labelNvidiaGpuComponents,
		},
		gke: {
			false: labelGkeComponents,
			true:  labelGkeGpuComponents,
		},
	}
	nvidiaLabelPrefix = getLabelName(common.Nvidia, false)
	gkeLabelPrefix    = getLabelName(gke, false)
	memTotal          = common.DromedaryCase(common.Mem, common.Total)
)

func GetNodeGpuSharingStrategy(cluster, nodeName string) (gss string) {
	if n := nodes[cluster][nodeName]; n != nil {
		gss = n.gpuSharingStrategy
	}
	return
}

func isGpuLabel(key string) bool {
	return strings.HasPrefix(key, nvidiaLabelPrefix) ||
		(strings.HasPrefix(key, gkeLabelPrefix) && (strings.Contains(key, common.Gpu) || strings.Contains(key, accelerator))) ||
		strings.Contains(key, nvidiaPciVendorId)
}

type gkeGpuData struct {
	modelName        string
	sharingStrategy  string
	maxSharedClients int
	partitionSize    string
}

func (g *gkeGpuData) hasData() bool {
	return g.modelName != common.Empty || g.sharingStrategy != common.Empty || g.maxSharedClients > 0 || g.partitionSize != common.Empty
}

func applyGpuLabels(cluster string, n *node, gpuLabels map[string]string) {
	ggd := &gkeGpuData{}
	common.SetLabelValue(cluster, &ggd.modelName, gpuLabels, getLabelName(gke, false, accelerator))
	common.SetLabelValue(cluster, &ggd.sharingStrategy, gpuLabels, getLabelName(gke, true, sharing, strategy))
	common.SetLabelValue(cluster, &ggd.maxSharedClients, gpuLabels, getLabelName(gke, false, common.Max, shared, clients, per, common.Gpu))
	common.SetLabelValue(cluster, &ggd.partitionSize, gpuLabels, getLabelName(gke, true, partition, common.Size))
	var nvidiaGpuPresent bool
	common.SetLabelValue(cluster, &nvidiaGpuPresent, gpuLabels, getLabelName(common.Nvidia, true, present))
	if !nvidiaGpuPresent {
		if ggd.hasData() {
			n.gpuVendor = common.Nvidia
			n.gpuModel = ggd.modelName
			n.gpuSharingStrategy = ggd.sharingStrategy
			if n.gpuSharingStrategy == mps {
				n.gpuMpsCapable = true
			}
			if ggd.maxSharedClients > 0 {
				n.gpuReplicas = ggd.maxSharedClients
			}
			if ggd.partitionSize != common.Empty {
				n.gpuMigCapable = true
				n.gpuMigStrategy = migSingle
			}
		}
		return
	}
	n.gpuVendor = common.Nvidia
	common.SetLabelValue(cluster, &n.gpuModel, gpuLabels, getLabelName(common.Nvidia, true, product))
	common.SetLabelValue(cluster, &n.gpuTotal, gpuLabels, getLabelName(common.Nvidia, true, common.Count))
	common.SetLabelValue(cluster, &n.gpuReplicas, gpuLabels, getLabelName(common.Nvidia, true, common.Replicas))
	common.SetLabelValue(cluster, &n.gpuMemPerDevice, gpuLabels, getLabelName(common.Nvidia, true, common.Memory))
	common.SetLabelValue(cluster, &n.gpuSharingStrategy, gpuLabels, getLabelName(common.Nvidia, true, sharing, strategy))
	common.SetLabelValue(cluster, &n.gpuMigCapable, gpuLabels, getLabelName(common.Nvidia, false, mig, capable))
	if n.gpuMigCapable {
		common.SetLabelValue(cluster, &n.gpuMigStrategy, gpuLabels, getLabelName(common.Nvidia, false, mig, strategy))
	}
	if ggd.partitionSize != common.Empty && n.gpuMigStrategy == common.Empty {
		n.gpuMigCapable = true
		n.gpuMigStrategy = migSingle
	}
	common.SetLabelValue(cluster, &n.gpuMpsCapable, gpuLabels, getLabelName(common.Nvidia, false, mps, capable))
	common.SetLabelValue(cluster, &n.gpuVgpuPresent, gpuLabels, getLabelName(common.Nvidia, false, vgpu, present))
}

func appendGpu(s []string) []string {
	return append(s, common.Gpu)
}

func getLabelName(labelProvider string, includeGpu bool, elements ...string) string {
	return common.SnakeCase(append(prefixComponents[labelProvider][includeGpu], elements...)...)
}

func (n *node) setGpuCounts() {
	gpuSlots := n.gpuCapacity
	if gpuSlots <= 0 {
		gpuSlots = n.gpuAllocatable
	}
	if gpuSlots <= 0 {
		return
	}
	migEnabled := n.gpuMigStrategy != "" && n.gpuMigStrategy != "none"
	// Replicas is a per-device factor, not the node-wide number of GPU slots.
	if n.gpuTotal == common.UnknownValue && n.gpuReplicas > 0 && gpuSlots%n.gpuReplicas == 0 {
		n.gpuTotal = gpuSlots / n.gpuReplicas
	}
	if n.gpuReplicas == common.UnknownValue && !migEnabled && n.gpuTotal > 0 && gpuSlots >= n.gpuTotal && gpuSlots%n.gpuTotal == 0 {
		n.gpuReplicas = gpuSlots / n.gpuTotal
	}
	if n.gpuTotal == common.UnknownValue && n.gpuSharingStrategy == "" && !migEnabled {
		n.gpuTotal = gpuSlots
		if n.gpuReplicas == common.UnknownValue && n.gpuVendor != "" {
			n.gpuReplicas = 1
		}
	}
}

func dcgmDeviceMetric(query string) string {
	return "max by (node, UUID, gpu, GPU_I_ID) (" + common.DcgmExporterLabelReplace(query) + ")"
}

func (n *node) applyGpuMemoryLabel() {
	if n.gpuMemPerDevice > 0 && n.gpuTotal > 0 {
		n.gpuMemTotal = n.gpuMemPerDevice * n.gpuTotal
	}
}

func dcgmNodeMemoryQuery() string {
	const perGPU = "sum by (node, UUID, gpu) "
	physical := perGPU + "(" + dcgmDeviceMetric(`DCGM_FI_DEV_FB_USED{GPU_I_ID=""} + DCGM_FI_DEV_FB_FREE{GPU_I_ID=""}`) + ")"
	instances := perGPU + "(" + dcgmDeviceMetric(`DCGM_FI_DEV_FB_USED{GPU_I_ID!=""} + DCGM_FI_DEV_FB_FREE{GPU_I_ID!=""}`) + ")"
	// Prefer the physical GPU's capacity when it and its MIG slices are both exported.
	return "sum by (node) (" + physical + " or " + instances + ")"
}

func GpuUtilizationInDevicesQuery() string {
	physical := "max by (node, UUID, gpu) (" + dcgmDeviceMetric(`DCGM_FI_DEV_GPU_UTIL{GPU_I_ID=""} <= 100`) + ")"
	instances := "avg by (node, UUID, gpu) (" + dcgmDeviceMetric(`DCGM_FI_DEV_GPU_UTIL{GPU_I_ID!=""} <= 100`) + ")"
	return "sum by (node) (" + physical + " or " + instances + ") / 100"
}
