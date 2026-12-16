package node

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	cconf "github.com/densify-dev/container-config/config"
	"github.com/densify-dev/container-data-collection/internal/common"
	"github.com/prometheus/common/model"
	"gopkg.in/yaml.v3"
)

func TestNetworkDeviceFilterKeepsUplinks(t *testing.T) {
	compile := func(selector string) *regexp.Regexp {
		pattern := strings.TrimSuffix(strings.TrimPrefix(selector, `{device!~"`), `"}`)
		return regexp.MustCompile("^(?:" + pattern + ")$")
	}
	excludedSpeed := compile(common.NetworkDeviceSelector)
	excludedTraffic := compile(common.NetworkTrafficDeviceSelector)
	for _, device := range []string{
		"lo", "cni0", "cbr0", "flannel.1", "cali12345", "veth12345", "cilium_host",
		"eni7f3c8a1b2d4", "azv012345", "vxlan-v6.calico", "wg-v6.cali",
		"br-int", "br-ex", "breth0", "ovn-k8s-mp0", "genev_sys_6081", "ovs-system",
		"a1b2c3d4e5f6789", "gke1234abcdef", "eth0.100", "bond0.200",
	} {
		if !excludedSpeed.MatchString(device) || !excludedTraffic.MatchString(device) {
			t.Errorf("internal/virtual device %q was not filtered", device)
		}
	}
	for _, device := range []string{"eth0", "ens5", "enX0", "eni0"} {
		if excludedSpeed.MatchString(device) || excludedTraffic.MatchString(device) {
			t.Errorf("uplink %q was filtered", device)
		}
	}
	if excludedSpeed.MatchString("bond0") {
		t.Errorf("bond0 should be kept for network speed")
	}
	if !excludedTraffic.MatchString("bond0") {
		t.Errorf("bond0 should be excluded from traffic sums to avoid double-counting member NICs")
	}
}

func TestNodeLabelsExcludeOnlyScrapeLabels(t *testing.T) {
	const cluster = "test-node-labels"
	t.Cleanup(func() {
		delete(nodes, cluster)
		delete(ClusterNodeRoles, cluster)
	})
	createNode(cluster, model.Matrix{{
		Metric: model.Metric{
			common.Node:                 "worker-1",
			"os_image":                  "Ubuntu 22.04",
			"kernel_version":            "6.1.0",
			"container_runtime_version": "containerd://1.7",
			"internal_ip":               "10.0.0.10",
			"job":                       "kube-state-metrics",
			"instance":                  "10.0.0.2:8080",
			"namespace":                 "kubex",
			"pod":                       "ksm-0",
			"service":                   "ksm",
			"endpoint":                  "http",
			"container":                 "kube-state-metrics",
			"prometheus":                "monitoring/k8s",
			"prometheus_replica":        "prom-0",
		},
	}})
	getNodeMetricString(cluster, model.Matrix{
		{Metric: model.Metric{common.Node: "worker-1", "label_topology_kubernetes_io_zone": "us-east-1a", "label_nvidia_com_gpu_present": "true", "job": "ksm", "instance": "10.0.0.2:8080"}},
		{Metric: model.Metric{common.Node: "worker-1", common.Role: "worker", "namespace": "kubex"}},
	})
	n := nodes[cluster]["worker-1"]
	for _, want := range []string{"os_image", "kernel_version", "container_runtime_version", "internal_ip", "label_topology_kubernetes_io_zone", "role"} {
		if n.labelMap[want] == "" {
			t.Errorf("expected node label %q to be preserved, got %v", want, n.labelMap)
		}
	}
	for _, drop := range []string{"job", "instance", "namespace", "pod", "service", "endpoint", "container", "prometheus", "prometheus_replica"} {
		if _, found := n.labelMap[drop]; found {
			t.Errorf("expected scrape label %q to be excluded, got %v", drop, n.labelMap)
		}
	}
	if n.gpuLabelMap["label_nvidia_com_gpu_present"] != "true" {
		t.Errorf("expected GPU label in gpuLabelMap, got %v", n.gpuLabelMap)
	}
}

func TestQueryWrapperRoutesOnlyToMatchingClusters(t *testing.T) {
	oldIndicators := common.NodeExporterIndicators
	common.NodeExporterIndicators = map[string][]string{
		common.HasNodeLabel:          {"labeled-cluster"},
		common.HasInstanceLabelPodIp: {"podip-cluster"},
	}
	t.Cleanup(func() { common.NodeExporterIndicators = oldIndicators })

	var wrappers []*QueryWrapper
	qws := GetQueryWrappers(&wrappers, queryWrappersMap)
	if len(qws) != 2 {
		t.Fatalf("expected 2 wrappers, got %d", len(qws))
	}
	nodeLabeled, podIP := qws[0], qws[1]
	if !nodeLabeled.MatchesCluster("labeled-cluster") || nodeLabeled.MatchesCluster("podip-cluster") {
		t.Fatalf("HasNodeLabel wrapper routed unexpectedly: labeled=%v podip=%v",
			nodeLabeled.MatchesCluster("labeled-cluster"), nodeLabeled.MatchesCluster("podip-cluster"))
	}
	if !podIP.MatchesCluster("podip-cluster") || podIP.MatchesCluster("labeled-cluster") {
		t.Fatalf("HasInstanceLabelPodIp wrapper routed unexpectedly: podip=%v labeled=%v",
			podIP.MatchesCluster("podip-cluster"), podIP.MatchesCluster("labeled-cluster"))
	}
	ff := nodeLabeled.FieldsFunc(overrideNodeNameFieldsFunc)
	if _, ok := ff("podip-cluster", []string{"worker-1"}); ok {
		t.Fatal("HasNodeLabel FieldsFunc should reject podip-cluster")
	}
	if fields, ok := ff("labeled-cluster", []string{"worker-1"}); !ok || fields[0] != "worker-1" {
		t.Fatalf("HasNodeLabel FieldsFunc rejected labeled-cluster: fields=%v ok=%v", fields, ok)
	}
}

func TestGpuCountsKeepReplicaFactorsSeparateFromAllocatable(t *testing.T) {
	for _, test := range []struct {
		name     string
		node     node
		replicas int
	}{
		{"dedicated GKE", node{gpuVendor: common.Nvidia, gpuTotal: common.UnknownValue, gpuAllocatable: 2, gpuReplicas: common.UnknownValue}, 1},
		{"four shared devices", node{gpuTotal: 4, gpuAllocatable: 16, gpuReplicas: common.UnknownValue}, 4},
		{"unhealthy GPU on DCGM-only unshared node", node{gpuTotal: 4, gpuCapacity: 4, gpuAllocatable: 3, gpuReplicas: common.UnknownValue}, 1},
		{"unhealthy GPU on DCGM-only shared node", node{gpuTotal: 4, gpuCapacity: 16, gpuAllocatable: 12, gpuReplicas: common.UnknownValue}, 4},
		{"all GPUs unhealthy with capacity known", node{gpuTotal: 4, gpuCapacity: 4, gpuAllocatable: 0, gpuReplicas: common.UnknownValue}, 1},
		{"allocatable without device information", node{gpuTotal: common.UnknownValue, gpuAllocatable: 16, gpuReplicas: common.UnknownValue}, common.UnknownValue},
	} {
		t.Run(test.name, func(t *testing.T) {
			test.node.setGpuCounts()
			if got := test.node.gpuReplicas; got != test.replicas {
				t.Fatalf("GPU replicas = %d, want %d", got, test.replicas)
			}
		})
	}
}

func TestGpuMemoryLabelUsesNodeDeviceCount(t *testing.T) {
	n := node{gpuMemPerDevice: 81920, gpuTotal: 8, gpuAllocatable: 32, gpuMemTotal: common.UnknownValue}
	n.applyGpuMemoryLabel()
	if n.gpuMemTotal != 655360 {
		t.Fatalf("node GPU memory = %d MiB, want 655360", n.gpuMemTotal)
	}
	n.gpuTotal = common.UnknownValue
	n.gpuMemTotal = 163840
	n.applyGpuMemoryLabel()
	if n.gpuMemTotal != 163840 {
		t.Fatal("a label with no device count replaced the DCGM total")
	}
	derived := node{gpuMemPerDevice: 81920, gpuTotal: common.UnknownValue, gpuAllocatable: 4, gpuReplicas: common.UnknownValue, gpuMemTotal: common.UnknownValue}
	derived.setGpuCounts()
	derived.applyGpuMemoryLabel()
	if derived.gpuMemTotal != 327680 {
		t.Fatalf("derived node GPU memory = %d MiB, want 327680", derived.gpuMemTotal)
	}
}

func TestGkeMigPartitionLabelPreventsReplicaInference(t *testing.T) {
	n := &node{gpuTotal: 2, gpuCapacity: 14, gpuAllocatable: 14, gpuReplicas: common.UnknownValue}
	applyGpuLabels("gke-cluster", n, map[string]string{
		"label_cloud_google_com_gke_accelerator":        "nvidia-tesla-a100",
		"label_cloud_google_com_gke_gpu_partition_size": "1g.5gb",
	})
	n.setGpuCounts()
	if !n.gpuMigCapable || n.gpuMigStrategy != "single" {
		t.Fatalf("expected MIG capable/single, got capable=%v strategy=%q", n.gpuMigCapable, n.gpuMigStrategy)
	}
	if n.gpuReplicas != common.UnknownValue {
		t.Fatalf("GKE MIG gpuReplicas = %d, want %d", n.gpuReplicas, common.UnknownValue)
	}
}

func TestNodeMemoryUsesEachExportersIdentity(t *testing.T) {
	promtool, err := exec.LookPath("promtool")
	if err != nil {
		t.Skip("promtool is required for PromQL evaluation")
	}
	wrapper := queryWrappersMap[common.HasInstanceLabelPodIp]
	var utilization string
	for q, wmh := range makeWmhMap(MemActualQuery(wrapper.ExporterLabel()), common.MemoryActualWorkload, common.MemoryActualUtilization, wrapper.ExporterLabel()) {
		if wmh == common.MemoryActualUtilization {
			utilization = q
		}
	}
	var nodeLabelUtilization string
	for q, wmh := range makeWmhMap(MemUsedQuery(common.Node), common.MemoryBytes, common.MemoryUtilization, common.Node) {
		if wmh == common.MemoryUtilization {
			nodeLabelUtilization = q
		}
	}
	fixture := fmt.Sprintf(`
tests:
  - input_series:
      - {series: 'node_memory_MemTotal_bytes{instance="10.0.0.1:9100"}', values: '100'}
      - {series: 'node_memory_MemTotal_bytes{instance="10.0.0.2:9100"}', values: '100'}
      - {series: 'node_memory_MemFree_bytes{instance="10.0.0.1:9100"}', values: '20'}
      - {series: 'node_memory_MemFree_bytes{instance="10.0.0.2:9100"}', values: '20'}
      - {series: 'node_memory_Cached_bytes{instance="10.0.0.1:9100"}', values: '10'}
      - {series: 'node_memory_Cached_bytes{instance="10.0.0.2:9100"}', values: '10'}
      - {series: 'node_memory_Buffers_bytes{instance="10.0.0.1:9100"}', values: '10'}
      - {series: 'node_memory_Buffers_bytes{instance="10.0.0.2:9100"}', values: '10'}
      - {series: 'node_memory_SReclaimable_bytes{instance="10.0.0.1:9100"}', values: '10'}
      - {series: 'node_memory_MemTotal_bytes{node="dup",job="j1"}', values: '100'}
      - {series: 'node_memory_MemTotal_bytes{node="dup",job="j2"}', values: '100'}
      - {series: 'node_memory_MemFree_bytes{node="dup",job="j1"}', values: '30'}
      - {series: 'node_memory_MemFree_bytes{node="dup",job="j2"}', values: '30'}
      - {series: 'kube_pod_info{pod="node-exporter-a",pod_ip="10.0.0.1",node="a"}', values: '1'}
      - {series: 'kube_pod_info{pod="node-exporter-b",pod_ip="10.0.0.2",node="b"}', values: '1'}
      - {series: 'kube_node_info{node="a"}', values: '1'}
      - {series: 'kube_node_info{node="b"}', values: '1'}
      - {series: 'kube_node_info{node="c"}', values: '1'}
      - {series: 'kube_node_info{node="d"}', values: '1'}
      - {series: 'container_memory_working_set_bytes{id="/",instance="kubelet-a:10250",kubernetes_io_hostname="a"}', values: '500'}
      - {series: 'container_memory_working_set_bytes{id="/",instance="kubelet-b:10250",node="b"}', values: '600'}
      - {series: 'container_memory_working_set_bytes{id="/",instance="c:10250"}', values: '700'}
      - {series: 'container_memory_working_set_bytes{id="/",instance="d"}', values: '800'}
      - {series: 'DCGM_FI_DEV_FB_USED{node="a",UUID="one",gpu="0"}', values: '5'}
      - {series: 'DCGM_FI_DEV_FB_FREE{node="a",UUID="one",gpu="0"}', values: '75'}
      - {series: 'DCGM_FI_DEV_FB_USED{node="a",UUID="one",gpu="0",GPU_I_ID="1"}', values: '1'}
      - {series: 'DCGM_FI_DEV_FB_FREE{node="a",UUID="one",gpu="0",GPU_I_ID="1"}', values: '19'}
      - {series: 'DCGM_FI_DEV_FB_USED{node="a",UUID="two",gpu="1",GPU_I_ID="1"}', values: '4'}
      - {series: 'DCGM_FI_DEV_FB_FREE{node="a",UUID="two",gpu="1",GPU_I_ID="1"}', values: '36'}
      - {series: 'DCGM_FI_DEV_FB_USED{node="a",UUID="two",gpu="1",GPU_I_ID="2"}', values: '0'}
      - {series: 'DCGM_FI_DEV_FB_FREE{node="a",UUID="two",gpu="1",GPU_I_ID="2"}', values: '40'}
      - {series: 'DCGM_FI_DEV_GPU_UTIL{node="a",UUID="one",gpu="0"}', values: '60'}
      - {series: 'DCGM_FI_DEV_GPU_UTIL{node="a",UUID="one",gpu="0",GPU_I_ID="1"}', values: '60'}
      - {series: 'DCGM_FI_DEV_GPU_UTIL{node="a",UUID="two",gpu="1",GPU_I_ID="1"}', values: '40'}
      - {series: 'DCGM_FI_DEV_GPU_UTIL{node="a",UUID="two",gpu="1",GPU_I_ID="2"}', values: '80'}
    promql_expr_test:
      - expr: %s
        eval_time: 0m
        exp_samples: [{labels: '{node="a"}', value: 50}, {labels: '{node="b"}', value: 60}]
      - expr: %s
        eval_time: 0m
        exp_samples: [{labels: '{node="dup"}', value: 70}]
      - expr: %s
        eval_time: 0m
        exp_samples: [{labels: '{}', value: 70}]
      - expr: %s
        eval_time: 0m
        exp_samples: [{labels: '{node="a"}', value: 500}, {labels: '{node="b"}', value: 600}, {labels: '{node="c"}', value: 700}, {labels: '{node="d"}', value: 800}]
      - expr: %s
        eval_time: 0m
        exp_samples: [{labels: '{node="a"}', value: 160}]
      - expr: %s
        eval_time: 0m
        exp_samples: [{labels: '{node="a"}', value: 1.2}]
`, wrapper.Query.Wrap(utilization), nodeLabelUtilization, fmt.Sprintf("sum(%s)", MemUsedQuery(common.Node)), workingSetQuery(), dcgmNodeMemoryQuery(), GpuUtilizationInDevicesQuery())
	path := filepath.Join(t.TempDir(), "memory.yaml")
	if err := os.WriteFile(path, []byte(fixture), 0600); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command(promtool, "test", "rules", path).CombinedOutput(); err != nil {
		t.Fatalf("promtool: %v\n%s", err, output)
	}
}

func TestNetworkWorkloadsDeduplicateScrapes(t *testing.T) {
	promtool, err := exec.LookPath("promtool")
	if err != nil {
		t.Skip("promtool is required for PromQL evaluation")
	}
	oldParams := common.Params
	common.Params = &cconf.Parameters{Collection: &cconf.CollectionParameters{SampleRateSt: "1"}}
	t.Cleanup(func() { common.Params = oldParams })

	var series, expressions []map[string]any
	add := func(metric, labels, values string) {
		series = append(series, map[string]any{"series": metric + "{" + labels + "}", "values": values})
	}
	// Two node-exporter scrape jobs on the same node-labeled host plus internal/virtual/bond interfaces and disk.
	for _, job := range []string{"a", "b"} {
		add("node_network_receive_bytes_total", fmt.Sprintf(`node="n1",instance="10.0.0.1:9100",job=%q,device="eth0"`, job), "0 200 400")
		add("node_network_transmit_bytes_total", fmt.Sprintf(`node="n1",instance="10.0.0.1:9100",job=%q,device="eth0"`, job), "0 100 200")
		for _, excluded := range []string{"veth123", "a1b2c3d4e5f6789", "gke1234abcdef", "br-ex", "eth0.100", "bond0"} {
			add("node_network_receive_bytes_total", fmt.Sprintf(`node="n1",instance="10.0.0.1:9100",job=%q,device=%q`, job, excluded), "0 900 1800")
			add("node_network_transmit_bytes_total", fmt.Sprintf(`node="n1",instance="10.0.0.1:9100",job=%q,device=%q`, job, excluded), "0 900 1800")
		}
		add("node_disk_read_bytes_total", fmt.Sprintf(`node="n1",instance="10.0.0.1:9100",job=%q,device="nvme0n1"`, job), "0 400 800")
		add("node_disk_written_bytes_total", fmt.Sprintf(`node="n1",instance="10.0.0.1:9100",job=%q,device="nvme0n1"`, job), "0 200 400")
	}
	// Pod-IP mode: two scrape jobs on the same pod IP.
	add("kube_pod_info", `node="n2",pod="node-exporter-n2",pod_ip="10.0.0.2"`, "1 1 1")
	for _, job := range []string{"a", "b"} {
		add("node_network_receive_bytes_total", fmt.Sprintf(`instance="10.0.0.2:9100",job=%q,device="ens5"`, job), "0 400 800")
		add("node_network_transmit_bytes_total", fmt.Sprintf(`instance="10.0.0.2:9100",job=%q,device="ens5"`, job), "0 200 400")
	}

	nodeWrapper := queryWrappersMap[common.HasNodeLabel]
	nodeQueries := common.NetworkWorkloadQueries(nodeWrapper.ExporterLabel())
	diskQueries := common.DiskWorkloadQueries(nodeWrapper.ExporterLabel())
	podIpWrapper := queryWrappersMap[common.HasInstanceLabelPodIp]
	podIpQueries := common.NetworkWorkloadQueries(podIpWrapper.ExporterLabel())

	// 200 bytes / 20s = 10 B/s rx, 100 bytes / 20s = 5 B/s tx on n1; 20 B/s rx, 10 B/s tx on n2.
	// Disk: 400 / 20s = 20 B/s read, 200 / 20s = 10 B/s write on n1.
	expressions = append(expressions,
		map[string]any{
			"expr":        nodeWrapper.SumQuery.Wrap(nodeQueries[common.NetReceivedBytes]),
			"eval_time":   "40s",
			"exp_samples": []map[string]any{{"labels": `{node="n1"}`, "value": 10}},
		},
		map[string]any{
			"expr":        nodeWrapper.SumQuery.Wrap(nodeQueries[common.NetTotalBytes]),
			"eval_time":   "40s",
			"exp_samples": []map[string]any{{"labels": `{node="n1"}`, "value": 15}},
		},
		map[string]any{
			"expr":        fmt.Sprintf("sum(sum(%s) by (%s))", nodeQueries[common.NetTotalBytes], nodeWrapper.ExporterLabel()),
			"eval_time":   "40s",
			"exp_samples": []map[string]any{{"labels": "{}", "value": 15}},
		},
		map[string]any{
			"expr":        podIpWrapper.SumQuery.Wrap(podIpQueries[common.NetTotalBytes]),
			"eval_time":   "40s",
			"exp_samples": []map[string]any{{"labels": `{node="n2"}`, "value": 30}},
		},
		map[string]any{
			"expr":        nodeWrapper.SumQuery.Wrap(diskQueries[common.DiskTotalBytes]),
			"eval_time":   "40s",
			"exp_samples": []map[string]any{{"labels": `{node="n1"}`, "value": 30}},
		},
		map[string]any{
			"expr":        fmt.Sprintf("sum(sum(%s) by (%s))", diskQueries[common.DiskTotalBytes], nodeWrapper.ExporterLabel()),
			"eval_time":   "40s",
			"exp_samples": []map[string]any{{"labels": "{}", "value": 30}},
		},
	)

	data, err := yaml.Marshal(map[string]any{"evaluation_interval": "20s", "tests": []map[string]any{{
		"interval": "20s", "input_series": series, "promql_expr_test": expressions,
	}}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "network.yaml")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command(promtool, "test", "rules", path).CombinedOutput(); err != nil {
		t.Fatalf("promtool: %v\n%s", err, output)
	}
}
