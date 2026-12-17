package container

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/densify-dev/container-data-collection/internal/common"
)

// exported_ labels are dropped by aggregation, so the replace must be applied to the raw metric inside it
func TestMakeKubexGpuQueryReplacesExportedLabelsBeforeAggregation(t *testing.T) {
	got := makeKubexGpuQuery("kubex_gpu_container_sm_utilization_percent_seconds_total", common.Avg, 5)
	want := `max by (namespace,pod,container) (avg by (namespace,pod,container,container_id) (` +
		common.ExportedLabelsReplace("rate(kubex_gpu_container_sm_utilization_percent_seconds_total{}[5m])") + `))`
	if got != want {
		t.Fatalf("makeKubexGpuQuery() = %q, want %q", got, want)
	}
}

func TestGpuWorkloadsAggregateDevicesBeforeThePodJoin(t *testing.T) {
	promtool, err := exec.LookPath("promtool")
	if err != nil {
		t.Skip("promtool is required for PromQL evaluation")
	}
	step := common.Step
	common.Step = 5 * time.Minute
	t.Cleanup(func() { common.Step = step })
	queries := makeGpuWorkloadQueries(5)
	dcgm := queries[0].baseQuery[common.Dcgm] + queries[1].baseQuery[common.Dcgm]
	memory := queries[3]
	generator := common.GpuQueryGenerator{UseSubquery: true, F: memory.queryFunc[common.KubexGpu]}
	kubex := strings.ReplaceAll(generator.GpuAggOverTimeQuery(memory.baseQuery[common.KubexGpu], common.Max), ":*1]", ":20s]")
	fixture := fmt.Sprintf(`
tests:
  - interval: 20s
    input_series:
      - series: 'DCGM_FI_DEV_GPU_UTIL{exported_namespace="ns",exported_pod="trainer",exported_container="app",UUID="one"}'
        values: '30+0x15'
      - series: 'DCGM_FI_DEV_GPU_UTIL{namespace="ns",pod="trainer",container="app",UUID="two"}'
        values: '50+0x15'
      - series: 'kube_pod_container_resource_requests{namespace="ns",pod="trainer",container="app",resource="%s",instance="a"}'
        values: '2+0x15'
      - series: 'kube_pod_container_resource_requests{namespace="ns",pod="trainer",container="app",resource="%s",instance="b"}'
        values: '2+0x15'
      - series: 'kubex_gpu_container_memory_bytes{namespace="ns",pod="trainer",container="app",container_id="test",gpu_uuid="one"}'
        values: '2097152+0x15'
      - series: 'kubex_gpu_container_memory_bytes{namespace="ns",pod="trainer",container="app",container_id="test",gpu_uuid="two"}'
        values: '3145728+0x15'
    promql_expr_test:
      - expr: %s
        eval_time: 5m
        exp_samples: [{labels: '{namespace="ns",pod="trainer",container="app"}', value: 0.8}]
      - expr: %s
        eval_time: 5m
        exp_samples: [{labels: '{namespace="ns",pod="trainer",container="app"}', value: 5}]
`, common.NvidiaGpuResource, common.NvidiaGpuResource, dcgm, kubex)
	path := filepath.Join(t.TempDir(), "gpu.yaml")
	if err := os.WriteFile(path, []byte(fixture), 0600); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command(promtool, "test", "rules", path).CombinedOutput(); err != nil {
		t.Fatalf("promtool: %v\n%s", err, output)
	}
}

func TestGpuWorkloadQueriesUseExportedLabels(t *testing.T) {
	for _, gwq := range makeGpuWorkloadQueries(5) {
		for ge, q := range gwq.baseQuery {
			if q == common.Empty || (ge == common.Dcgm && gwq.appendToPrevious) {
				continue
			}
			if !strings.Contains(q, common.ExportedNamespace) {
				t.Errorf("%s (%s): query %q does not map exported_ labels", gwq.metricName, ge, q)
			}
		}
	}
}
