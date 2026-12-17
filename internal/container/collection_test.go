package container

import (
	"encoding/csv"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/densify-dev/container-data-collection/internal/common"
	"github.com/prometheus/common/model"
)

func TestDaemonSetSizePrefersScheduledWithPerDaemonSetFallback(t *testing.T) {
	promtool, err := exec.LookPath("promtool")
	if err != nil {
		t.Skip("promtool is required for PromQL evaluation")
	}
	fixture := fmt.Sprintf(`
tests:
  - input_series:
      - {series: 'kube_daemonset_status_current_number_scheduled{namespace="ns",daemonset="present",job="a"}', values: '8'}
      - {series: 'kube_daemonset_status_number_available{namespace="ns",daemonset="present",job="b"}', values: '6'}
      - {series: 'kube_daemonset_status_number_available{namespace="ns",daemonset="fallback"}', values: '2'}
      - {series: 'kube_daemonset_status_current_number_scheduled{namespace="ns",daemonset="zero"}', values: '0'}
      - {series: 'kube_daemonset_status_number_available{namespace="ns",daemonset="zero"}', values: '1'}
    promql_expr_test:
      - expr: %s
        eval_time: 0m
        exp_samples:
          - {labels: '{namespace="ns",daemonset="present"}', value: 8}
          - {labels: '{namespace="ns",daemonset="fallback"}', value: 2}
          - {labels: '{namespace="ns",daemonset="zero"}', value: 0}
`, daemonSetSizeQuery)
	path := filepath.Join(t.TempDir(), "daemonset.yaml")
	if err := os.WriteFile(path, []byte(fixture), 0600); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command(promtool, "test", "rules", path).CombinedOutput(); err != nil {
		t.Fatalf("promtool: %v\n%s", err, output)
	}
}

func TestJvmLabelsDoNotAffectContainerLookup(t *testing.T) {
	const cluster = "standard-label-test"
	standard := &model.SampleStream{Metric: model.Metric{
		"namespace": "app", "pod": "pod-1", "container": "main",
	}}
	ownerships[cluster] = make(clusterOwnerships)
	t.Cleanup(func() {
		delete(namespaces, cluster)
		delete(ownerships, cluster)
	})
	addContainerAndOwners(cluster, model.Matrix{standard})

	mh := &metricHolder{metric: jvmRuntimeInfo}
	mh.getContainerMetric(cluster, model.Matrix{&model.SampleStream{Metric: model.Metric{
		"__name__": "target_info", "telemetry_sdk_language": "java",
		"namespace": "app", "pod_name": "pod-1", "container_name": "main",
	}}})

	c, _, ok := getContainer(cluster, standard)
	if !ok {
		t.Fatal("nonstandard JVM labels prevented standard container lookup")
	}
	if len(c.runtimes.runtimes) != 0 {
		t.Fatal("JVM sample with only legacy identity labels matched a container")
	}

	mh.metric = common.Memory
	mh.getContainerMetric(cluster, model.Matrix{&model.SampleStream{
		Metric: standard.Metric,
		Values: []model.SamplePair{{Value: 64 * 1024 * 1024}},
	}})
	if c.memory != 64 {
		t.Fatalf("standard memory metric = %d MiB, want 64", c.memory)
	}

	mh.metric = jvmRuntimeInfo
	mh.getContainerMetric(cluster, model.Matrix{standard})
	if _, ok := c.runtimes.getRuntime(JvmRuntimeName); !ok {
		t.Fatal("JVM sample with standard identity labels did not match its container")
	}
}

func TestResourceWorkloadSpansPodReplacements(t *testing.T) {
	c := &container{}
	producer := &containerWorkloadProducer{c: c}
	metric := common.CpuRequests
	add := func(samples ...model.SamplePair) bool {
		return producer.collectResource(metric, &model.SampleStream{Values: samples}, common.MCores[float64])
	}
	if !add(model.SamplePair{Timestamp: 2, Value: 0.25}, model.SamplePair{Timestamp: 3, Value: 0.25}) {
		t.Fatal("first sample series did not set the attribute")
	}
	if add(model.SamplePair{Timestamp: 1, Value: 0.1}, model.SamplePair{Timestamp: 2, Value: 0.5}) {
		t.Fatal("earlier replica overwrote the attribute")
	}
	workload := c.resources[metric]
	if len(workload.values) != 3 || workload.values[1] != 0.1 || workload.values[2] != 0.5 || workload.values[3] != 0.25 {
		t.Fatalf("unexpected replica merge: %v", workload.values)
	}
}

func TestOrphanHpaAttributesHaveTargetsAndMatchTheHeader(t *testing.T) {
	isolateOwnerships(t)
	t.Chdir(t.TempDir())
	const cluster, namespaceName = "cluster", "app"
	path := common.GetExtraFileNameByType(cluster, common.Hpa, common.Attributes)
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	oldHpas := hpaMaps
	hpaMaps = map[bool]hpaMap{
		true: {}, false: {},
	}
	t.Cleanup(func() { hpaMaps = oldHpas })
	target := func(metric string, value model.SampleValue, ts model.Time) *model.SampleStream {
		return &model.SampleStream{
			Metric: model.Metric{
				common.Namespace: namespaceName, model.LabelName(hpath.getTypeLabelName()): "orphan",
				model.LabelName(strKind): "Deployment", model.LabelName(strName): "missing",
				model.LabelName(metricNameLabel): model.LabelValue(metric), model.LabelName(metricTargetTypeLabel): "utilization",
			},
			Values: []model.SamplePair{{Timestamp: ts, Value: value}},
		}
	}
	hpath.getHpa(cluster, model.Matrix{
		target("cpu", 60, 1000),
		target("cpu", 70, 2000),
		target("memory", 50, 2000),
		target("cpu", 70, 2000),
	})
	writeHpaAttrs(cluster, hpaMaps[false][cluster])
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	rows, err := csv.NewReader(file).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || len(rows[0]) != 11 || rows[1][5] != "orphan" || rows[1][10] != "cpu|utilization|70.000###memory|utilization|50.000" {
		t.Fatalf("unexpected HPA CSV: %v", rows)
	}
	hpath.getHpaMetricString(cluster, model.Matrix{{
		Metric: model.Metric{common.Namespace: namespaceName, model.LabelName(hpath.getTypeLabelName()): "label-only"},
	}})
	labelOnly := hpaMaps[false][cluster][namespaceName]["label-only"]
	if labelOnly == nil || len(labelOnly.targetMetrics) != 0 {
		t.Fatalf("expected no placeholder target metrics for label-only HPA, got %+v", labelOnly)
	}
}

func TestHpaMergeKeepsContainerResourceTargetsSeparate(t *testing.T) {
	isolateOwnerships(t)
	const cluster, namespaceName, hpaName = "cluster", "app", "multi-container"
	oldHpas := hpaMaps
	hpaMaps = map[bool]hpaMap{
		true: {}, false: {},
	}
	t.Cleanup(func() { hpaMaps = oldHpas })
	target := func(container string, value model.SampleValue, ts model.Time) *model.SampleStream {
		m := model.Metric{
			common.Namespace: namespaceName, model.LabelName(hpath.getTypeLabelName()): hpaName,
			model.LabelName(strKind): "Deployment", model.LabelName(strName): "web",
			model.LabelName(metricNameLabel): "cpu", model.LabelName(metricTargetTypeLabel): "utilization",
		}
		if container != "" {
			m[common.Container] = model.LabelValue(container)
		}
		return &model.SampleStream{
			Metric: m,
			Values: []model.SamplePair{{Timestamp: ts, Value: value}},
		}
	}
	hpath.getHpa(cluster, model.Matrix{
		target("main", 40, 2000),
		target("sidecar", 90, 2000),
		target("main", 40, 2000),
		target("sidecar", 90, 2000),
	})
	h := hpaMaps[false][cluster][namespaceName][hpaName]
	if h == nil || len(h.targetMetrics) != 2 {
		t.Fatalf("expected 2 container target metrics, got %+v", h)
	}
	if got := h.targetMetrics[0].String() + hpaSeparator + h.targetMetrics[1].String(); got != "cpu|utilization|40.000###cpu|utilization|90.000" {
		t.Fatalf("unexpected target metrics: %s", got)
	}
	if h.metricTargetValue != common.UnknownValueFloat {
		t.Fatalf("expected unknown scalar metricTargetValue for multiple targets, got %v", h.metricTargetValue)
	}
	if h.metricTargetType != "utilization" {
		t.Fatalf("expected metricTargetType to remain utilization, got %q", h.metricTargetType)
	}

	// When Prometheus renames KSM's container label to exported_container, use it over the scrape target container.
	const exportedHpaName = "exported-container"
	exportedTarget := func(exportedContainer string, value model.SampleValue) *model.SampleStream {
		return &model.SampleStream{
			Metric: model.Metric{
				common.Namespace: namespaceName, model.LabelName(hpath.getTypeLabelName()): exportedHpaName,
				model.LabelName(strKind): "Deployment", model.LabelName(strName): "web",
				model.LabelName(metricNameLabel): "cpu", model.LabelName(metricTargetTypeLabel): "utilization",
				common.Container: "kube-state-metrics", model.LabelName(common.ExportedContainer): model.LabelValue(exportedContainer),
			},
			Values: []model.SamplePair{{Timestamp: 2000, Value: value}},
		}
	}
	hpath.getHpa(cluster, model.Matrix{
		exportedTarget("main", 40),
		exportedTarget("sidecar", 90),
	})
	eh := hpaMaps[false][cluster][namespaceName][exportedHpaName]
	if eh == nil || len(eh.targetMetrics) != 2 {
		t.Fatalf("expected 2 exported_container target metrics, got %+v", eh)
	}
}

func TestContainerPowerStateSeparatesPodIncarnationsByUid(t *testing.T) {
	promtool, err := exec.LookPath("promtool")
	if err != nil {
		t.Skip("promtool is required for PromQL evaluation")
	}
	stsq := containerPowerStateQuery(5)
	reqQuery := fmt.Sprintf(`max(kube_pod_container_resource_requests{resource="cpu"} unless on (namespace,pod,container) (%s == 0)) by (pod,namespace,container,resource)`, stsq)
	fixture := fmt.Sprintf(`
tests:
  - interval: 1m
    input_series:
      - series: 'kube_pod_container_info{namespace="ns",pod="db-0",uid="old",container="app",job="ksm-a"}'
        values: '1 1 1 1 _ _'
      - series: 'kube_pod_container_status_terminated{namespace="ns",pod="db-0",uid="old",container="app",job="ksm-a"}'
        values: '1 1 1 1 _ _'
      - series: 'kube_pod_container_info{namespace="ns",pod="db-0",uid="new",container="app",job="ksm-a"}'
        values: '_ _ _ _ 1 1'
      - series: 'kube_pod_container_status_terminated{namespace="ns",pod="db-0",uid="new",container="app",job="ksm-a"}'
        values: '_ _ _ _ 0 0'
      - series: 'kube_pod_container_resource_requests{namespace="ns",pod="db-0",uid="new",container="app",resource="cpu",job="ksm-a"}'
        values: '_ _ _ _ 0.5 0.5'
      - series: 'kube_pod_container_info{namespace="ns",pod="done-0",uid="job1",container="app",job="ksm-a"}'
        values: '1 1 1 1 1 1'
      - series: 'kube_pod_container_info{namespace="ns",pod="done-0",uid="job1",container="app",job="ksm-b"}'
        values: '1 1 1 1 1 1'
      - series: 'kube_pod_container_status_terminated{namespace="ns",pod="done-0",uid="job1",container="app",job="ksm-a"}'
        values: '1 1 1 1 1 1'
      - series: 'kube_pod_container_status_terminated{namespace="ns",pod="done-0",uid="job1",container="app",job="ksm-b"}'
        values: '1 1 1 1 1 1'
      - series: 'kube_pod_container_resource_requests{namespace="ns",pod="done-0",uid="job1",container="app",resource="cpu",job="ksm-a"}'
        values: '0.25 0.25 0.25 0.25 0.25 0.25'
      - series: 'kube_pod_container_resource_requests{namespace="ns",pod="done-0",uid="job1",container="app",resource="cpu",job="ksm-b"}'
        values: '0.25 0.25 0.25 0.25 0.25 0.25'
      - series: 'kube_pod_container_info{namespace="ns",pod="restart-0",uid="u1",container="app",container_id="old",job="ksm-a"}'
        values: '1 1 1 1 _ _'
      - series: 'kube_pod_container_info{namespace="ns",pod="restart-0",uid="u1",container="app",container_id="old",job="ksm-b"}'
        values: '1 1 1 1 _ _'
      - series: 'kube_pod_container_info{namespace="ns",pod="restart-0",uid="u1",container="app",container_id="new",job="ksm-a"}'
        values: '_ _ _ _ 1 1'
      - series: 'kube_pod_container_info{namespace="ns",pod="restart-0",uid="u1",container="app",container_id="new",job="ksm-b"}'
        values: '_ _ _ _ 1 1'
      - series: 'kube_pod_container_status_terminated{namespace="ns",pod="restart-0",uid="u1",container="app",job="ksm-a"}'
        values: '1 1 1 1 0 0'
      - series: 'kube_pod_container_status_terminated{namespace="ns",pod="restart-0",uid="u1",container="app",job="ksm-b"}'
        values: '1 1 1 1 0 0'
      - series: 'kube_pod_container_resource_requests{namespace="ns",pod="restart-0",uid="u1",container="app",resource="cpu",job="ksm-a"}'
        values: '0.75 0.75 0.75 0.75 0.75 0.75'
    promql_expr_test:
      - expr: %s
        eval_time: 5m
        exp_samples:
          - {labels: '{namespace="ns",pod="db-0",container="app"}', value: 1}
          - {labels: '{namespace="ns",pod="done-0",container="app"}', value: 0}
          - {labels: '{namespace="ns",pod="restart-0",container="app"}', value: 1}
      - expr: %s
        eval_time: 5m
        exp_samples:
          - {labels: '{namespace="ns",pod="db-0",container="app",resource="cpu"}', value: 0.5}
          - {labels: '{namespace="ns",pod="restart-0",container="app",resource="cpu"}', value: 0.75}
`, stsq, reqQuery)
	path := filepath.Join(t.TempDir(), "powerstate.yaml")
	if err := os.WriteFile(path, []byte(fixture), 0600); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command(promtool, "test", "rules", path).CombinedOutput(); err != nil {
		t.Fatalf("promtool: %v\n%s", err, output)
	}
}

func TestGpuMemoryCapacityDoesNotSumSequentialAllocations(t *testing.T) {
	isolateOwnerships(t)
	const cluster, nsName, podName, containerName = "cluster", "ns", "trainer-0", "app"
	owner := &k8sObject{
		objectId:   &objectId{kind: common.StatefulSet, name: "trainer"},
		containers: map[string]*container{containerName: {}},
	}
	namespaces[cluster] = map[string]*namespace{
		nsName: {objects: map[string]*k8sObject{owner.Key(nsName): owner}},
	}
	ownerships[cluster] = map[string]*ownership{
		(&objectId{kind: common.Pod, name: podName}).Key(nsName): newOwnership(common.StatefulSet, "trainer"),
	}
	mh := &metricHolder{metric: common.GpuMemoryTotal, gpuExporter: common.Dcgm}
	mh.getContainerMetric(cluster, model.Matrix{
		{
			Metric: model.Metric{common.Namespace: nsName, common.Pod: podName, common.Container: containerName, common.Node: "node-1"},
			Values: []model.SamplePair{{Timestamp: 1, Value: 81920}, {Timestamp: 2, Value: 81920}},
		},
		{
			Metric: model.Metric{common.Namespace: nsName, common.Pod: podName, common.Container: containerName, common.Node: "node-2"},
			Values: []model.SamplePair{{Timestamp: 3, Value: 81920}, {Timestamp: 4, Value: 81920}},
		},
	})
	c := owner.containers[containerName]
	cap := c.gpuMemoryByPod[podName]
	if cap == nil || cap.byTime[cap.latest] != 81920 {
		t.Fatalf("rescheduled StatefulSet pod capacity = %+v, want 81920 at latest timestamp", cap)
	}
	// Concurrent second GPU model on the same latest timestamp is summed, and Kubex overrides DCGM.
	mh.gpuExporter = common.KubexGpu
	mh.getContainerMetric(cluster, model.Matrix{
		{
			Metric: model.Metric{common.Namespace: nsName, common.Pod: podName, common.Container: containerName, common.Node: "node-2", model.LabelName(common.GpuModel): "A100"},
			Values: []model.SamplePair{{Timestamp: 4, Value: 40960}},
		},
		{
			Metric: model.Metric{common.Namespace: nsName, common.Pod: podName, common.Container: containerName, common.Node: "node-2", model.LabelName(common.GpuModel): "H100"},
			Values: []model.SamplePair{{Timestamp: 4, Value: 81920}},
		},
	})
	cap = c.gpuMemoryByPod[podName]
	if cap == nil || cap.source != common.KubexGpu || cap.byTime[cap.latest] != 122880 {
		t.Fatalf("Kubex concurrent capacity = %+v, want 122880", cap)
	}
}

func TestRestartsWorkloadAggregatesOwnedPodsAndDeduplicatesKsm(t *testing.T) {
	promtool, err := exec.LookPath("promtool")
	if err != nil {
		t.Skip("promtool is required for PromQL evaluation")
	}
	stsq := containerPowerStateQuery(5)
	fstsq := fmt.Sprintf(" unless on (namespace,pod,container) (%s == 0)", stsq)
	baseQuery := restartsWorkloadBaseQuery(5, fstsq)

	ownedClauses := make(map[string]*queryProcessorBuilder)
	buildGroupClause(ownedClauses, true, directlyOwnedGroupClause, true)
	var ownedClause string
	for c := range ownedClauses {
		ownedClause = c
	}
	unownedClauses := make(map[string]*queryProcessorBuilder)
	buildGroupClause(unownedClauses, false, unownedGroupClause, true)
	var unownedClause string
	for c := range unownedClauses {
		unownedClause = c
	}

	ownedQuery := workloadQueryString(common.Sum, baseQuery, common.Empty, ownedClause)
	unownedQuery := workloadQueryString(common.Sum, baseQuery, common.Empty, unownedClause)

	fixture := fmt.Sprintf(`
tests:
  - interval: 1m
    input_series:
      - series: 'kube_pod_owner{namespace="ns",pod="ds-a",owner_kind="DaemonSet",owner_name="agent",instance="ksm-1"}'
        values: '1 1 1 1 1 1'
      - series: 'kube_pod_owner{namespace="ns",pod="ds-a",owner_kind="DaemonSet",owner_name="agent",instance="ksm-2"}'
        values: '1 1 1 1 1 1'
      - series: 'kube_pod_owner{namespace="ns",pod="ds-b",owner_kind="DaemonSet",owner_name="agent",instance="ksm-1"}'
        values: '1 1 1 1 1 1'
      - series: 'kube_pod_owner{namespace="ns",pod="ds-b",owner_kind="DaemonSet",owner_name="agent",instance="ksm-2"}'
        values: '1 1 1 1 1 1'
      - series: 'kube_pod_owner{namespace="ns",pod="solo",owner_kind="<none>",owner_name="<none>",instance="ksm-1"}'
        values: '1 1 1 1 1 1'
      - series: 'kube_pod_owner{namespace="ns",pod="solo",owner_kind="<none>",owner_name="<none>",instance="ksm-2"}'
        values: '1 1 1 1 1 1'
      - series: 'kube_pod_container_info{namespace="ns",pod="ds-a",uid="u1",container="app",instance="ksm-1"}'
        values: '1 1 1 1 1 1'
      - series: 'kube_pod_container_info{namespace="ns",pod="ds-b",uid="u2",container="app",instance="ksm-1"}'
        values: '1 1 1 1 1 1'
      - series: 'kube_pod_container_info{namespace="ns",pod="solo",uid="u3",container="app",instance="ksm-1"}'
        values: '1 1 1 1 1 1'
      - series: 'kube_pod_init_container_info{namespace="ns",pod="ds-a",uid="u1",container="sidecar",restart_policy="Always",instance="ksm-1"}'
        values: '1 1 1 1 1 1'
      - series: 'kube_pod_init_container_info{namespace="ns",pod="ds-a",uid="u1",container="sidecar",restart_policy="Always",instance="ksm-2"}'
        values: '1 1 1 1 1 1'
      - series: 'kube_pod_container_status_restarts_total{namespace="ns",pod="ds-a",container="app",instance="ksm-1"}'
        values: '0 0 1 1 1 1'
      - series: 'kube_pod_container_status_restarts_total{namespace="ns",pod="ds-a",container="app",instance="ksm-2"}'
        values: '0 0 1 1 1 1'
      - series: 'kube_pod_container_status_restarts_total{namespace="ns",pod="ds-b",container="app",instance="ksm-1"}'
        values: '0 0 2 2 2 2'
      - series: 'kube_pod_container_status_restarts_total{namespace="ns",pod="ds-b",container="app",instance="ksm-2"}'
        values: '0 0 2 2 2 2'
      - series: 'kube_pod_init_container_status_restarts_total{namespace="ns",pod="ds-a",container="sidecar",instance="ksm-1"}'
        values: '0 0 0 1 1 1'
      - series: 'kube_pod_init_container_status_restarts_total{namespace="ns",pod="ds-a",container="sidecar",instance="ksm-2"}'
        values: '0 0 0 1 1 1'
      - series: 'kube_pod_container_status_restarts_total{namespace="ns",pod="solo",container="app",instance="ksm-1"}'
        values: '0 0 2 2 2 2'
      - series: 'kube_pod_container_status_restarts_total{namespace="ns",pod="solo",container="app",instance="ksm-2"}'
        values: '0 0 2 2 2 2'
    promql_expr_test:
      - expr: %s
        eval_time: 5m
        exp_samples:
          - {labels: '{namespace="ns",owner_kind="DaemonSet",owner_name="agent",container="app"}', value: 3}
          - {labels: '{namespace="ns",owner_kind="DaemonSet",owner_name="agent",container="sidecar"}', value: 1}
          - {labels: '{namespace="ns",owner_kind="<none>",owner_name="<none>",container="app"}', value: 2}
      - expr: %s
        eval_time: 5m
        exp_samples:
          - {labels: '{namespace="ns",pod="solo",container="app"}', value: 2}
`, ownedQuery, unownedQuery)
	path := filepath.Join(t.TempDir(), "restarts.yaml")
	if err := os.WriteFile(path, []byte(fixture), 0600); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command(promtool, "test", "rules", path).CombinedOutput(); err != nil {
		t.Fatalf("promtool: %v\n%s", err, output)
	}
}
