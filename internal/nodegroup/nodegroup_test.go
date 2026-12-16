package nodegroup

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	cconf "github.com/densify-dev/container-config/config"
	"github.com/densify-dev/container-data-collection/internal/common"
	"github.com/densify-dev/container-data-collection/internal/node"
	"github.com/prometheus/common/model"
	"gopkg.in/yaml.v3"
)

func TestCpuUtilizationWeightsCoresAcrossReportingNodes(t *testing.T) {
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
	for index, cores := range []int{2, 16, 32} {
		name := fmt.Sprintf("node%d", index)
		ip := fmt.Sprintf("10.0.0.%d", index+1)
		add("kube_pod_info", fmt.Sprintf(`node=%q,pod=%q,pod_ip=%q`, name, "node-exporter-"+name, ip), "1 1 1")
		add("kube_node_labels", fmt.Sprintf(`node=%q,label_pool="workers"`, name), "1 1 1")
		for cpu := range cores {
			identity := fmt.Sprintf(`instance=%q,cpu="%d"`, ip+":9100", cpu)
			add("node_cpu_seconds_total", identity+`,job="a",mode="idle"`, "0 20 40")
			if index < 2 {
				add("node_cpu_seconds_total", identity+`,job="a",mode="user"`, []string{"0 20 40", "0 0 0"}[index])
			}
			// Duplicate scrape job on node0 must not double its weight in group/cluster aggregates.
			if index == 0 {
				add("node_cpu_seconds_total", identity+`,job="b",mode="idle"`, "0 20 40")
				add("node_cpu_seconds_total", identity+`,job="b",mode="user"`, "0 20 40")
			}
		}
	}
	feature := &labelFeature{labelNames: []model.LabelName{"label_pool"}}
	wrapper := QueryWrappersMap(feature)[common.HasInstanceLabelPodIp]
	group := common.FormatRepeatedAuto(node.AggregateCpuUtilizationQuery(wrapper.ExporterLabel(), wrapper.Query.Wrap), "label_pool")
	cluster := node.AggregateCpuUtilizationQuery(wrapper.ExporterLabel(), func(q string) string { return "sum(" + q + ")" })
	for _, test := range []struct{ query, labels string }{{group, `{label_pool="workers"}`}, {cluster, "{}"}} {
		expressions = append(expressions, map[string]any{
			"expr": test.query, "eval_time": "40s",
			"exp_samples": []map[string]any{{"labels": test.labels, "value": (2.0 / 18.0) * 100}},
		})
	}
	// Separate HasNodeLabel cluster: two scrapes with different instances on node0 plus an unlabeled stray scrape.
	var labeledSeries []map[string]any
	addLabeled := func(metric, labels, values string) {
		labeledSeries = append(labeledSeries, map[string]any{"series": metric + "{" + labels + "}", "values": values})
	}
	for index, cores := range []int{2, 16} {
		name := fmt.Sprintf("labeled%d", index)
		addLabeled("kube_node_labels", fmt.Sprintf(`node=%q,label_pool="workers"`, name), "1 1 1")
		for _, job := range []string{"a", "b"} {
			addLabeled("node_memory_MemTotal_bytes", fmt.Sprintf(`node=%q,instance="10.1.0.%d:9100",job=%q`, name, index+1, job), "100 100 100")
			addLabeled("node_memory_MemFree_bytes", fmt.Sprintf(`node=%q,instance="10.1.0.%d:9100",job=%q`, name, index+1, job), "30 30 30")
		}
		for cpu := range cores {
			addLabeled("node_cpu_seconds_total", fmt.Sprintf(`node=%q,instance="10.1.0.%d:9100",cpu="%d",job="a",mode="idle"`, name, index+1, cpu), "0 20 40")
			addLabeled("node_cpu_seconds_total", fmt.Sprintf(`node=%q,instance="10.1.0.%d:9100",cpu="%d",job="a",mode="user"`, name, index+1, cpu), []string{"0 20 40", "0 0 0"}[index])
			if index == 0 {
				addLabeled("node_cpu_seconds_total", fmt.Sprintf(`node=%q,instance="10.1.1.%d:9100",cpu="%d",job="b",mode="idle"`, name, index+1, cpu), "0 20 40")
				addLabeled("node_cpu_seconds_total", fmt.Sprintf(`node=%q,instance="10.1.1.%d:9100",cpu="%d",job="b",mode="user"`, name, index+1, cpu), "0 20 40")
				addLabeled("node_cpu_seconds_total", fmt.Sprintf(`instance="10.1.2.%d:9100",cpu="%d",job="unlabeled",mode="idle"`, index+1, cpu), "0 20 40")
				addLabeled("node_cpu_seconds_total", fmt.Sprintf(`instance="10.1.2.%d:9100",cpu="%d",job="unlabeled",mode="user"`, index+1, cpu), "0 20 40")
			}
		}
	}
	nodeWrapper := QueryWrappersMap(feature)[common.HasNodeLabel]
	groupMem := common.FormatRepeatedAuto(nodeWrapper.Query.Wrap(node.MemUsedQuery(nodeWrapper.ExporterLabel())), "label_pool")
	data, err := yaml.Marshal(map[string]any{"evaluation_interval": "20s", "tests": []map[string]any{
		{"interval": "20s", "input_series": series, "promql_expr_test": expressions},
		{"interval": "20s", "input_series": labeledSeries, "promql_expr_test": []map[string]any{
			{
				"expr":        node.AggregateCpuUtilizationQuery(common.Node, func(q string) string { return "sum(" + q + ")" }),
				"eval_time":   "40s",
				"exp_samples": []map[string]any{{"labels": "{}", "value": (2.0 / 18.0) * 100}},
			},
			{
				"expr":        groupMem,
				"eval_time":   "40s",
				"exp_samples": []map[string]any{{"labels": `{label_pool="workers"}`, "value": 140}},
			},
		}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "cpu.yaml")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command(promtool, "test", "rules", path).CombinedOutput(); err != nil {
		t.Fatalf("promtool: %v\n%s", err, output)
	}
}

func TestGroupIdentityAndNodeMembership(t *testing.T) {
	const cluster = "test-group-identity"
	clusterFeatures[cluster] = &labelFeature{labelNames: []model.LabelName{KarpenterLabel, EksLabel}}
	t.Cleanup(func() {
		delete(clusterFeatures, cluster)
		delete(nodeGroups, cluster)
	})
	createNodeGroup(cluster, model.Matrix{
		{Metric: model.Metric{KarpenterLabel: "default", common.Node: "worker2"}},
		{Metric: model.Metric{KarpenterLabel: "default", common.Node: "worker"}},
		{Metric: model.Metric{KarpenterLabel: "default", common.Node: "worker"}},
	}, KarpenterLabel)
	createNodeGroup(cluster, model.Matrix{
		{Metric: model.Metric{EksLabel: "default", common.Node: "managed"}},
	}, EksLabel)
	pool, managed := groupKey{KarpenterLabel, "default"}, groupKey{EksLabel, "default"}
	groups := nodeGroups[cluster]
	if len(groups) != 2 || groups[pool].currentSize != 2 || groups[managed].currentSize != 1 {
		t.Fatalf("unexpected group memberships: %v", groups)
	}
	if outputGroupName(cluster, pool) != "default" || !strings.HasSuffix(outputGroupName(cluster, managed), ":default") {
		t.Fatal("colliding groups must have distinct output identities")
	}
}

func TestNodeGroupResourceQueriesPromQL(t *testing.T) {
	promtool, err := exec.LookPath("promtool")
	if err != nil {
		t.Skip("promtool is required for PromQL evaluation")
	}
	previous := roleEng
	roleEng = &roleEngine{coreQuery: buildCoreQuery([]string{"control-plane", "master", "infra", "worker"})}
	t.Cleanup(func() { roleEng = previous })
	var series, expressions []map[string]any
	add := func(metric, labels string, value float64) {
		series = append(series, map[string]any{"series": metric + "{" + labels + "}", "values": fmt.Sprint(value)})
	}
	groups := map[string]int{"control-plane": 1, "master": 1, "infra": 1, "worker": 2, "other": 1}
	for group, count := range groups {
		for i := 0; i < count; i++ {
			node := fmt.Sprintf("%s-%d", group, i)
			add("kube_node_role", fmt.Sprintf(`node="%s",role="%s"`, node, group), 1)
			add("kube_node_labels", fmt.Sprintf(`node="%s",label_pool="%s"`, node, group), 1)
			for _, resource := range []string{common.Cpu, common.Memory} {
				unit, capacity, legacy := 1.0, 4.0, "cpu_cores"
				if resource == common.Memory {
					unit, capacity, legacy = 1024*1024, 1000, "memory_bytes"
				}
				add("kube_node_status_capacity", fmt.Sprintf(`node="%s",resource="%s"`, node, resource), capacity*unit)
				add("kube_node_status_allocatable", fmt.Sprintf(`node="%s",resource="%s"`, node, resource), capacity*unit)
				for _, qualifier := range []string{"requests", "limits"} {
					for _, state := range []string{"Running", "Succeeded", "Failed", "Pending", "terminated"} {
						pod := node + "-" + state
						identity := fmt.Sprintf(`namespace="ns",pod="%s",uid="%s"`, pod, pod)
						phase := state
						if state == "terminated" {
							phase = "Running"
						}
						// Add phase and status metrics only once per pod.
						if resource == common.Cpu && qualifier == "requests" {
							add("kube_pod_status_phase", identity+fmt.Sprintf(`,phase="%s"`, phase), 1)
							add("kube_pod_init_container_info", identity+`,container="sidecar",restart_policy="Always"`, 1)
							if state == "terminated" {
								add("kube_pod_container_status_terminated", identity+`,container="app"`, 1)
								add("kube_pod_init_container_status_terminated", identity+`,container="sidecar"`, 1)
							}
						}
						value := 0.25
						if resource == common.Memory {
							value = 100
						}
						for _, instance := range []string{"a", "b"} {
							labels := identity + fmt.Sprintf(`,node="%s",instance="%s"`, node, instance)
							add("kube_pod_container_resource_"+qualifier, labels+fmt.Sprintf(`,container="app",resource="%s"`, resource), value*unit)
							add("kube_pod_container_resource_"+qualifier+"_"+legacy, labels+`,container="app"`, value*unit)
							add("kube_pod_init_container_resource_"+qualifier, labels+fmt.Sprintf(`,container="sidecar",resource="%s"`, resource), value*unit/2)
						}
					}
				}
			}
		}
	}
	add("kube_node_role", `node="worker-0",role="gpu"`, 1)
	expressions = append(expressions, map[string]any{
		"expr":      `count by (role) (` + buildCoreQuery([]string{"control-plane", "worker"}) + `)`,
		"eval_time": "0m",
		"exp_samples": []map[string]any{
			{"labels": `{role="control-plane"}`, "value": 1}, {"labels": `{role="worker"}`, "value": 2},
			{"labels": `{role="master"}`, "value": 1}, {"labels": `{role="infra"}`, "value": 1}, {"labels": `{role="other"}`, "value": 1},
		},
	})
	for _, feature := range []clusterFeature{&labelFeature{labelNames: []model.LabelName{"label_pool"}}, &roleFeature{}} {
		label := feature.LabelNames()[0]
		check := func(query string, extraLabels string, perNode float64) {
			var samples []map[string]any
			for group, count := range groups {
				samples = append(samples, map[string]any{
					"labels": fmt.Sprintf(`{%s="%s"%s}`, label, group, extraLabels), "value": perNode * float64(count),
				})
			}
			expressions = append(expressions, map[string]any{"expr": query, "eval_time": "0m", "exp_samples": samples})
		}
		configSuffix := QuerySuffixFmt(feature, common.ConfigSt, true)
		metricSuffix := generateQuery(QuerySuffixFmt(feature, common.Metric, false), label, func(s string) string { return s }) + ")"
		for _, qualifier := range qualifiers {
			for _, unified := range []bool{true, false} {
				for resource, core := range resourceCoreQueries[qualifier][unified] {
					value := 250.0
					if resource == common.Memory {
						value = 100
					}
					if unified {
						value *= 1.5
					}
					query := fmt.Sprintf("sum(sum(%s%s) by (node)%s", core, operands[resource], configSuffix)
					check(generateQuery(query, label, func(s string) string { return s }), "", value)
				}
			}
		}
		for _, resource := range []string{common.Cpu, common.Memory} {
			capacity, request, suffix := 4.0, 0.375, ""
			if resource == common.Memory {
				capacity, request, suffix = 1000*1024*1024, 150, "/1024/1024"
			}
			core := resourceCoreQueries[common.Request][true][resource]
			requests := fmt.Sprintf("sum(sum(%s%s) by (node)%s", core, suffix, metricSuffix)
			check(requests, "", request)
			allocatable := fmt.Sprintf(`sum(sum(kube_node_status_allocatable{resource="%s"}) by (node)%s`, resource, metricSuffix)
			rawRequests := fmt.Sprintf("sum(sum(%s) by (node)%s", core, metricSuffix)
			// Reservation is a ratio, so each group's size cancels out.
			query := "100 * " + rawRequests + " / " + allocatable
			var samples []map[string]any
			percent := 9.375
			if resource == common.Memory {
				percent = 15
			}
			for group := range groups {
				samples = append(samples, map[string]any{"labels": fmt.Sprintf(`{%s="%s"}`, label, group), "value": percent})
			}
			expressions = append(expressions, map[string]any{"expr": query, "eval_time": "0m", "exp_samples": samples})
			capacityQuery := fmt.Sprintf(`sum(kube_node_status_capacity{resource="%s"}%s`, resource, QuerySuffixFmt(feature, common.ConfigSt, true, common.Resource))
			check(generateQuery(capacityQuery, label, func(s string) string { return s }, common.Resource), fmt.Sprintf(`,resource="%s"`, resource), capacity)
		}
	}
	data, err := yaml.Marshal(map[string]any{"evaluation_interval": "1m", "tests": []map[string]any{{
		"interval": "1m", "input_series": series, "promql_expr_test": expressions,
	}}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "queries.yml")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command(promtool, "test", "rules", path).CombinedOutput(); err != nil {
		t.Fatalf("promtool: %v\n%s", err, output)
	}
}
