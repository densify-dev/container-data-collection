package node

import (
	"fmt"
	"math"
	"slices"

	"github.com/densify-dev/container-data-collection/internal/common"
	"github.com/prometheus/common/model"
)

var indicators = make(map[string]int)

var ClusterNodeRoles = make(map[string]map[model.LabelValue]bool)

func getNode(cluster string, ss *model.SampleStream, nodeLabel model.LabelName) (n *node, f bool) {
	var nodeLabelValue model.LabelValue
	nodeLabelValue, f = ss.Metric[nodeLabel]
	if f {
		nodeValue := string(nodeLabelValue)
		n, f = nodes[cluster][nodeValue]
	}
	return
}

const (
	ephemeralStorage = "ephemeral_storage"
	hugePages        = "hugepages_2Mi"
)

func setValue(what *int, value float64) {
	*what = int(value)
}

func setValueIfUnknown(what *int, value float64) {
	if *what == common.UnknownValue {
		setValue(what, value)
	}
}

type metricHolder struct {
	name      string
	labelName model.LabelName
	wrapper   *QueryWrapper
}

func (mh *metricHolder) getNodeMetric(cluster string, result model.Matrix) {
	if !mh.wrapper.MatchesCluster(cluster) {
		return
	}
	if result.Len() > 0 {
		switch mh.name {
		case common.Capacity, common.Allocatable, common.Limits, common.Requests:
			indicators[mh.name] = indicators[mh.name] + 1
		default:
		}
	}
	for _, ss := range result {
		n, ok := getNode(cluster, ss, mh.labelName)
		if !ok {
			continue
		}
		value := common.LastValue(ss)
		res := ss.Metric[common.Resource]
		nwp := &nodeWorkloadProducer{cluster: cluster, node: n}
		switch mh.name {
		case common.Capacity:
			switch res {
			case common.Cpu:
				setValue(&n.cpuCapacity, value)
				n.cpuCapacityMcores = common.IntMCores(value)
			case common.Memory:
				setValue(&n.memCapacity, value)
			case model.LabelValue(common.NvidiaGpuResource):
				setValue(&n.gpuCapacity, value)
			case model.LabelValue(common.Pods):
				setValue(&n.podsCapacity, value)
			case ephemeralStorage:
				setValue(&n.ephemeralStorageCapacity, value)
			case hugePages:
				setValue(&n.hugepages2MiCapacity, value)
			}
		case common.Allocatable:
			switch res {
			case common.Cpu:
				setValue(&n.cpuAllocatable, value)
				n.cpuAllocatableMcores = common.IntMCores(value)
			case common.Memory:
				setValue(&n.memAllocatable, value)
			case model.LabelValue(common.NvidiaGpuResource):
				setValue(&n.gpuAllocatable, value)
			case model.LabelValue(common.Pods):
				setValue(&n.podsAllocatable, value)
			case ephemeralStorage:
				setValue(&n.ephemeralStorageAllocatable, value)
			case hugePages:
				setValue(&n.hugepages2MiAllocatable, value)
			}
		case common.CpuCapacity:
			setValue(&n.cpuCapacity, value)
			n.cpuCapacityMcores = common.IntMCores(value)
		case common.MemCapacity:
			setValue(&n.memCapacity, value)
		case common.PodsCapacity:
			setValue(&n.podsCapacity, value)
		case common.CpuAllocatable:
			setValue(&n.cpuAllocatable, value)
			n.cpuAllocatableMcores = common.IntMCores(value)
		case common.MemAllocatable:
			setValue(&n.memAllocatable, value)
		case common.PodsAllocatable:
			setValue(&n.podsAllocatable, value)
		case common.NetSpeedBytes:
			setValue(&n.netSpeedBytes, value)
		case common.MemTotal:
			setValue(&n.memTotal, value)
		case common.Limits:
			switch res {
			case common.Cpu:
				n.cpuLimit = common.IntMCores(value)
				common.WriteWorkload(nwp, nodeWorkloadWriters, common.CpuLimits, ss, common.MCores[float64])
			case common.Memory:
				setValue(&n.memLimit, common.MiB(value))
				common.WriteWorkload(nwp, nodeWorkloadWriters, common.MemoryLimits, ss, common.MiB[float64])
			case model.LabelValue(common.NvidiaGpuResource):
				setValue(&n.gpuLimit, value)
				common.WriteWorkload(nwp, nodeWorkloadWriters, common.GpuLimits, ss, nil)
			case model.LabelValue(common.EphemeralStorage):
				common.WriteWorkload(nwp, nodeWorkloadWriters, common.EphemeralStorageLimits, ss, nil)
			}
		case common.Requests:
			switch res {
			case common.Cpu:
				n.cpuRequest = common.IntMCores(value)
				common.WriteWorkload(nwp, nodeWorkloadWriters, common.CpuRequests, ss, common.MCores[float64])
			case common.Memory:
				setValue(&n.memRequest, common.MiB(value))
				common.WriteWorkload(nwp, nodeWorkloadWriters, common.MemoryRequests, ss, common.MiB[float64])
			case model.LabelValue(common.NvidiaGpuResource):
				setValue(&n.gpuRequest, value)
				common.WriteWorkload(nwp, nodeWorkloadWriters, common.GpuRequests, ss, nil)
			case model.LabelValue(common.EphemeralStorage):
				common.WriteWorkload(nwp, nodeWorkloadWriters, common.EphemeralStorageRequests, ss, nil)
			}
		case common.CpuLimit:
			n.cpuLimit = int(math.Round(value))
			common.WriteWorkload(nwp, nodeWorkloadWriters, common.CpuLimits, ss, nil)
		case common.CpuRequest:
			n.cpuRequest = int(math.Round(value))
			common.WriteWorkload(nwp, nodeWorkloadWriters, common.CpuRequests, ss, nil)
		case common.MemLimit:
			setValue(&n.memLimit, value)
			common.WriteWorkload(nwp, nodeWorkloadWriters, common.MemoryLimits, ss, nil)
		case common.MemRequest:
			setValue(&n.memRequest, value)
			common.WriteWorkload(nwp, nodeWorkloadWriters, common.MemoryRequests, ss, nil)
		case common.ModelName:
			// override existing model name from node labels
			if mn := string(ss.Metric[model.LabelName(common.ModelName)]); mn != common.Empty {
				n.gpuModel = mn
			}
		case common.GpuMemoryTotal:
			if n.gpuMemTotal == common.UnknownValue {
				setValue(&n.gpuMemTotal, value)
			}
		case gpuTotalMetric:
			setValueIfUnknown(&n.gpuTotal, value)
		}
	}
}

// getNodeMetricString is used to parse the label-based results from Prometheus related to nodes and store them
func getNodeMetricString(cluster string, result model.Matrix) {
	for _, ss := range result {
		n, ok := getNode(cluster, ss, common.Node)
		if !ok {
			continue
		}
		dstMaps := []map[string]string{n.labelMap, n.gpuLabelMap}
		l := len(dstMaps)
		srcMaps := make([]map[string]string, 0, l)
		for i := 0; i < l; i++ {
			srcMaps = append(srcMaps, make(map[string]string, len(ss.Metric)))
		}
		// split the labels into two maps, a general one for the node and a specific one for the GPU
		for key, value := range ss.Metric {
			k := string(key)
			v := string(value)
			if isGpuLabel(k) {
				srcMaps[1][k] = v
			} else if !common.IsScrapeLabel(k) {
				srcMaps[0][k] = v
			}
			// record the role as an applicable role for the cluster (required for nodegroups)
			if key == common.Role {
				var nodeRoles map[model.LabelValue]bool
				if nodeRoles, ok = ClusterNodeRoles[cluster]; !ok {
					nodeRoles = make(map[model.LabelValue]bool)
					ClusterNodeRoles[cluster] = nodeRoles
				}
				nodeRoles[value] = true
			}
		}
		applyGpuLabels(cluster, n, srcMaps[1])
		for i := 0; i < l; i++ {
			for key, value := range srcMaps[i] {
				common.AddToLabelMap(key, value, dstMaps[i])
			}
		}
	}
}

func getNodeTaints(cluster string, result model.Matrix) {
	for _, ss := range result {
		n, ok := getNode(cluster, ss, common.Node)
		if !ok {
			continue
		}
		t := &taint{
			key:    string(ss.Metric[common.Key]),
			value:  string(ss.Metric[common.Value]),
			effect: string(ss.Metric[common.Effect]),
		}
		if slices.ContainsFunc(n.taints, func(existing *taint) bool { return *existing == *t }) {
			continue
		}
		n.taints = append(n.taints, t)
	}
}

type nodeWorkloadProducer struct {
	cluster string
	node    *node
}

func (nwp *nodeWorkloadProducer) GetCluster() string {
	return nwp.cluster
}

func (nwp *nodeWorkloadProducer) GetEntityKind() string {
	return common.NodeEntityKind
}

func (nwp *nodeWorkloadProducer) GetRowPrefixes() []string {
	return []string{fmt.Sprintf("%s,%s", nwp.cluster, overrideNodeName(nwp.cluster, nwp.node.name))}
}

func (nwp *nodeWorkloadProducer) ShouldWrite(_ string) bool {
	return true
}
