package container

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/densify-dev/container-data-collection/internal/common"
	v1 "github.com/prometheus/client_golang/api/prometheus/v1"
	"github.com/prometheus/common/model"
	"gopkg.in/yaml.v3"
)

func TestEventQueriesAreSingleLine(t *testing.T) {
	isolateOwnerships(t)
	detectedOwnershipTypes[common.ReplicaSet] = map[string]map[string]bool{"c": {common.Deployment: true}}
	detectedOwnershipTypes[common.Job] = map[string]map[string]bool{"c": {common.CronJob: true}}
	detectedOwnershipTypes[common.ReplicationController] = map[string]map[string]bool{"c": {common.DeploymentConfig: true}}

	passes := buildEventQueryPasses(time.Hour)
	if len(passes) != 3 {
		t.Fatalf("len(passes) = %d, want 3", len(passes))
	}
	clauses := buildGroupClauses(common.Event)
	if len(clauses) != 5 {
		t.Fatalf("len(clauses) = %d, want 5", len(clauses))
	}
	for _, pass := range passes {
		if strings.ContainsAny(pass.baseQuery, "\r\n") {
			t.Fatalf("pass %d baseQuery contains newline: %q", pass.kind, pass.baseQuery)
		}
		for clause := range clauses {
			q := pass.baseQuery + clause
			if strings.ContainsAny(q, "\r\n") {
				t.Fatalf("pass %d full query contains newline: %q", pass.kind, q)
			}
		}
	}
}

func TestProcessExitEventProviderDecode(t *testing.T) {
	end := time.Unix(1798003600, 0).UTC()
	start := end.Add(-time.Hour)
	peep := &ProcessExitEventProvider{PromRange: &v1.Range{Start: start, End: end, Step: 20 * time.Second}}

	// Exact Unix timestamp with count = 1 and exitCode = 137, isPid1 = true.
	ts1 := int64(1798001800)
	tv := peep.TimeAndValues(&model.SamplePair{
		Timestamp: model.TimeFromUnix(1798001820),
		Value:     model.SampleValue(float64(ts1) + 0.137 + fractionOffset),
	})
	if tv == nil || tv.Time != model.TimeFromUnix(ts1) || tv.Values != "137,true" || tv.Count != 1 {
		t.Fatalf("single exact event = %+v, want ts=%d 137,true count=1", tv, ts1)
	}

	// Exact Unix timestamp with count = 2 and exitCode = 255, isPid1 = true.
	tv = peep.TimeAndValues(&model.SamplePair{
		Timestamp: model.TimeFromUnix(1798001820),
		Value:     model.SampleValue(float64(2*ts1) + 0.255 + fractionOffset),
	})
	if tv == nil || tv.Time != model.TimeFromUnix(ts1) || tv.Values != "255,true" || tv.Count != 2 {
		t.Fatalf("multi-restart exact event = %+v, want ts=%d 255,true count=2", tv, ts1)
	}

	// Small (+2s) worker-node NTP clock skew past End must still unpack count=1 (not Ceil->2).
	skewTs := end.Unix() + 2
	tv = peep.TimeAndValues(&model.SamplePair{
		Timestamp: model.TimeFromUnix(end.Unix()),
		Value:     model.SampleValue(float64(skewTs) + 0.001 + fractionOffset),
	})
	if tv == nil || tv.Time != model.TimeFromUnix(skewTs) || tv.Values != "1,true" || tv.Count != 1 {
		t.Fatalf("clock-skewed event = %+v, want ts=%d 1,true count=1", tv, skewTs)
	}

	// Boundary exit 30s before Start (first scraped just after Start) is kept (within 5m grace).
	boundaryTs := start.Unix() - 30
	tv = peep.TimeAndValues(&model.SamplePair{
		Timestamp: model.TimeFromUnix(start.Unix() + 20),
		Value:     model.SampleValue(float64(boundaryTs) + 0.002 + fractionOffset),
	})
	if tv == nil || tv.Time != model.TimeFromUnix(boundaryTs) || tv.Values != "2,true" || tv.Count != 1 {
		t.Fatalf("boundary event = %+v, want ts=%d 2,true count=1", tv, boundaryTs)
	}

	// Stale historical timestamp (hours before Start, e.g., after >5m KSM outage) is rejected.
	staleTs := start.Add(-2 * time.Hour).Unix()
	if got := peep.TimeAndValues(&model.SamplePair{
		Timestamp: model.TimeFromUnix(1798001820),
		Value:     model.SampleValue(float64(staleTs) + 0.001 + fractionOffset),
	}); got != nil {
		t.Fatalf("stale event should be rejected, got %+v", got)
	}

	// Step-timestamp events (Query 2 State.Terminated & Query 3 singleProcessOOMKill).
	stepTime := model.TimeFromUnix(1798002000)
	if tv = peep.TimeAndValues(&model.SamplePair{Timestamp: stepTime, Value: 1.5}); tv == nil || tv.Time != stepTime || tv.Values != "0,true" || tv.Count != 1 {
		t.Fatalf("Query 2 Completed = %+v, want 0,true", tv)
	}
	if tv = peep.TimeAndValues(&model.SamplePair{Timestamp: stepTime, Value: 2.6371}); tv == nil || tv.Time != stepTime || tv.Values != "137,false" || tv.Count != 2 {
		t.Fatalf("Query 3 child OOM = %+v, want 137,false count=2", tv)
	}
	if tv = peep.TimeAndValues(&model.SamplePair{Timestamp: stepTime, Value: model.SampleValue(math.NaN())}); tv != nil {
		t.Fatalf("NaN sample should return nil, got %+v", tv)
	}
}

func TestThreePassEventDeduplicationAndCsvOutput(t *testing.T) {
	isolateOwnerships(t)
	const cluster, ns = "ocp-cluster", "kubex"
	pth.getOwners(cluster, model.Matrix{
		ownershipSample(ns, "pod", "vpa-pod", "ReplicaSet", "vpa-rs"),
		ownershipSample(ns, "pod", "job-never-pod", "Job", "unowned-job"),
		ownershipSample(ns, "pod", "job-never-pod-2", "Job", "unowned-job"),
		ownershipSample(ns, "pod", "job-onfail-pod", "Job", "onfail-job"),
		ownershipSample(ns, "pod", "oom-group-pod", "Job", "oom-group-job"),
		ownershipSample(ns, "pod", "sup-pod", "Job", "sup-job"),
		ownershipSample(ns, "pod", "child-oom-ok-pod", "Job", "child-oom-ok-job"),
		ownershipSample(ns, "pod", "child-oom-fast-pod", "Job", "child-oom-fast-job"),
		ownershipSample(ns, "pod", "child-oom-err-pod", "Job", "child-oom-err-job"),
		ownershipSample(ns, "pod", "child-oom-restart-fast-pod", "Job", "child-oom-restart-fast-job"),
	})
	rsth.getOwners(cluster, model.Matrix{
		ownershipSample(ns, "replicaset", "vpa-rs", "Deployment", "vpa"),
	})
	addContainerAndOwners(cluster, model.Matrix{
		containerSample(ns, "vpa-pod"),
		containerSample(ns, "job-never-pod"),
		containerSample(ns, "job-never-pod-2"),
		containerSample(ns, "job-onfail-pod"),
		containerSample(ns, "oom-group-pod"),
		containerSample(ns, "sup-pod"),
		containerSample(ns, "child-oom-ok-pod"),
		containerSample(ns, "child-oom-fast-pod"),
		containerSample(ns, "child-oom-err-pod"),
		containerSample(ns, "child-oom-restart-fast-pod"),
	})

	end := time.Unix(1797970800, 0).UTC()
	start := end.Add(-time.Hour)
	peep := &ProcessExitEventProvider{PromRange: &v1.Range{Start: start, End: end, Step: 2 * time.Minute}}
	// Simulate OpenShift intervals: KSM = 120s, kubelet/cAdvisor = 60s.
	acc := newClusterEventAccumulator(2*time.Minute, time.Minute)

	clauses := make(map[string]*queryProcessorBuilder)
	buildGroupClause(clauses, true, directlyOwnedGroupClause, false)
	var directProc *common.QueryProcessor
	for _, b := range clauses {
		directProc = b.getQueryProcessor()
	}
	rsClauses := make(map[string]*queryProcessorBuilder)
	buildGroupClause(rsClauses, true, replicaSetGroupClause, false)
	var rsProc *common.QueryProcessor
	for _, b := range rsClauses {
		rsProc = b.getQueryProcessor()
	}

	// Pass 1 (LastTerminationState):
	// 1) vpa-pod crashes at T_exact=1797968259 with exact exitCode=255 (plus duplicate step emission to verify within-pass dedup).
	// 2) job-onfail-pod crashes at T_exact=1797968300 with exitCode=2.
	// 3) child-oom-err-pod exits with 42 after a child OOMKill caught by Pass 3 10s earlier -> BOTH events kept (42 != 137)!
	// 4) child-oom-restart-fast-pod exits with 42 + last_terminated_reason="OOMKilled" (childOomHint), cAdvisor missed it -> BOTH events emitted!
	acc.addMatrix(cluster, passLastTerminated, model.Matrix{
		{
			Metric: model.Metric{"namespace": ns, "pod": "vpa-pod", "uid": "u-vpa", "container": "main", "owner_kind": "Deployment", "owner_name": "vpa"},
			Values: []model.SamplePair{
				{Timestamp: model.TimeFromUnix(1797968400), Value: model.SampleValue(1797968259.0 + 0.255 + fractionOffset)},
				{Timestamp: model.TimeFromUnix(1797968520), Value: model.SampleValue(1797968259.0 + 0.255 + fractionOffset)},
			},
		},
	}, rsProc, peep)
	acc.addMatrix(cluster, passLastTerminated, model.Matrix{
		{
			Metric: model.Metric{"namespace": ns, "pod": "job-onfail-pod", "uid": "u-of", "container": "main", "owner_kind": "Job", "owner_name": "onfail-job"},
			Values: []model.SamplePair{
				{Timestamp: model.TimeFromUnix(1797968400), Value: model.SampleValue(1797968300.0 + 0.002 + fractionOffset)},
			},
		},
		{
			Metric: model.Metric{"namespace": ns, "pod": "child-oom-err-pod", "uid": "u-ce", "container": "main", "owner_kind": "Job", "owner_name": "child-oom-err-job"},
			Values: []model.SamplePair{
				{Timestamp: model.TimeFromUnix(1797970400), Value: model.SampleValue(1797970310.0 + 0.042 + childOomHintFraction + fractionOffset)},
			},
		},
		{
			Metric: model.Metric{"namespace": ns, "pod": "child-oom-restart-fast-pod", "uid": "u-crf", "container": "main", "owner_kind": "Job", "owner_name": "child-oom-restart-fast-job"},
			Values: []model.SamplePair{
				{Timestamp: model.TimeFromUnix(1797970500), Value: model.SampleValue(1797970450.0 + 0.042 + childOomHintFraction + fractionOffset)},
			},
		},
	}, directProc, peep)

	// Pass 2 (State.Terminated):
	// 1) vpa-pod transient pre-restart State.Terminated at T_step=1797968280 (+21s) with mappedCode=1 -> MUST BE SUPPRESSED!
	// 2) job-onfail-pod rapid retry succeeds (Completed -> mappedCode=0) at T_step=1797968360 (+60s) -> MUST BE KEPT (different zero/non-zero polarity)!
	// 3) job-never-pod & job-never-pod-2 unowned Job fail out of chronological order (1797969100 before 1797969000) -> MUST BE SORTED CHRONOLOGICALLY!
	// 4) oom-group-pod unowned Job OOMKilled (mappedCode=137) at T_step=1797969600 -> MUST BE KEPT!
	// 5) child-oom-ok-pod terminated with reason="OOMKilled" + phase="Succeeded" (1.5001 -> 0,true + childOomHint) 10s after Pass 3 OOM -> BOTH events kept, no duplicate!
	// 6) child-oom-fast-pod terminated with reason="OOMKilled" + phase="Succeeded" (1.5001 -> 0,true + childOomHint), cAdvisor missed it -> synthesizes 137,false + 0,true!
	acc.addMatrix(cluster, passStateTerminated, model.Matrix{
		{
			Metric: model.Metric{"namespace": ns, "pod": "vpa-pod", "uid": "u-vpa", "container": "main", "owner_kind": "Deployment", "owner_name": "vpa"},
			Values: []model.SamplePair{{Timestamp: model.TimeFromUnix(1797968280), Value: 1.501}},
		},
	}, rsProc, peep)
	acc.addMatrix(cluster, passStateTerminated, model.Matrix{
		{
			Metric: model.Metric{"namespace": ns, "pod": "job-onfail-pod", "uid": "u-of", "container": "main", "owner_kind": "Job", "owner_name": "onfail-job"},
			Values: []model.SamplePair{{Timestamp: model.TimeFromUnix(1797968360), Value: 1.5}},
		},
		{
			Metric: model.Metric{"namespace": ns, "pod": "job-never-pod-2", "uid": "u-nev-2", "container": "main", "owner_kind": "Job", "owner_name": "unowned-job"},
			Values: []model.SamplePair{{Timestamp: model.TimeFromUnix(1797969100), Value: 1.501}},
		},
		{
			Metric: model.Metric{"namespace": ns, "pod": "job-never-pod", "uid": "u-nev", "container": "main", "owner_kind": "Job", "owner_name": "unowned-job"},
			Values: []model.SamplePair{{Timestamp: model.TimeFromUnix(1797969000), Value: 1.501}},
		},
		{
			Metric: model.Metric{"namespace": ns, "pod": "oom-group-pod", "uid": "u-og", "container": "main", "owner_kind": "Job", "owner_name": "oom-group-job"},
			Values: []model.SamplePair{{Timestamp: model.TimeFromUnix(1797969600), Value: 1.637}},
		},
		{
			Metric: model.Metric{"namespace": ns, "pod": "child-oom-ok-pod", "uid": "u-cok", "container": "main", "owner_kind": "Job", "owner_name": "child-oom-ok-job"},
			Values: []model.SamplePair{{Timestamp: model.TimeFromUnix(1797970210), Value: 1.5001}},
		},
		{
			Metric: model.Metric{"namespace": ns, "pod": "child-oom-fast-pod", "uid": "u-cf", "container": "main", "owner_kind": "Job", "owner_name": "child-oom-fast-job"},
			Values: []model.SamplePair{{Timestamp: model.TimeFromUnix(1797970250), Value: 1.5001}},
		},
	}, directProc, peep)

	// Pass 3 (cAdvisor container_oom_events_total):
	// 1) oom-group-pod group sweep (count=5) observed by 60s cAdvisor at 1797969540 (-60s before 120s KSM step) -> MUST BE SUPPRESSED!
	// 2) sup-pod true singleProcessOOMKill child kill (count=1) at 1797970200 (no container exit) -> MUST BE KEPT as 137,false!
	// 3) child-oom-ok-pod child kill at 1797970200 (-10s before PID 1 exited 0) -> MUST BE KEPT (0 != 137) and covers childOomHint!
	// 4) child-oom-err-pod child kill at 1797970300 (-10s before PID 1 exited 42) -> MUST BE KEPT (42 != 137) and covers childOomHint!
	acc.addMatrix(cluster, passSingleProcessOom, model.Matrix{
		{
			Metric: model.Metric{"namespace": ns, "pod": "oom-group-pod", "container": "main", "owner_kind": "Job", "owner_name": "oom-group-job"},
			Values: []model.SamplePair{{Timestamp: model.TimeFromUnix(1797969540), Value: 5.6371}},
		},
		{
			Metric: model.Metric{"namespace": ns, "pod": "sup-pod", "container": "main", "owner_kind": "Job", "owner_name": "sup-job"},
			Values: []model.SamplePair{{Timestamp: model.TimeFromUnix(1797970200), Value: 1.6371}},
		},
		{
			Metric: model.Metric{"namespace": ns, "pod": "child-oom-ok-pod", "container": "main", "owner_kind": "Job", "owner_name": "child-oom-ok-job"},
			Values: []model.SamplePair{{Timestamp: model.TimeFromUnix(1797970200), Value: 1.6371}},
		},
		{
			Metric: model.Metric{"namespace": ns, "pod": "child-oom-err-pod", "container": "main", "owner_kind": "Job", "owner_name": "child-oom-err-job"},
			Values: []model.SamplePair{{Timestamp: model.TimeFromUnix(1797970300), Value: 1.6371}},
		},
	}, directProc, peep)

	var buf bytes.Buffer
	if err := writeRecordedEvents(&buf, cluster, acc.finalEvents()); err != nil {
		t.Fatal(err)
	}
	rows, err := csv.NewReader(&buf).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	want := [][]string{
		{cluster, ns, "child-oom-err-job", "Job", "main", common.FormatTimeInSec(1797970300), "137", "false"},
		{cluster, ns, "child-oom-err-job", "Job", "main", common.FormatTimeInSec(1797970310), "42", "true"},
		{cluster, ns, "child-oom-fast-job", "Job", "main", common.FormatTimeInSec(1797970250), "137", "false"},
		{cluster, ns, "child-oom-fast-job", "Job", "main", common.FormatTimeInSec(1797970250), "0", "true"},
		{cluster, ns, "child-oom-ok-job", "Job", "main", common.FormatTimeInSec(1797970200), "137", "false"},
		{cluster, ns, "child-oom-ok-job", "Job", "main", common.FormatTimeInSec(1797970210), "0", "true"},
		{cluster, ns, "child-oom-restart-fast-job", "Job", "main", common.FormatTimeInSec(1797970450), "137", "false"},
		{cluster, ns, "child-oom-restart-fast-job", "Job", "main", common.FormatTimeInSec(1797970450), "42", "true"},
		{cluster, ns, "onfail-job", "Job", "main", common.FormatTimeInSec(1797968300), "2", "true"},
		{cluster, ns, "onfail-job", "Job", "main", common.FormatTimeInSec(1797968360), "0", "true"},
		{cluster, ns, "oom-group-job", "Job", "main", common.FormatTimeInSec(1797969600), "137", "true"},
		{cluster, ns, "sup-job", "Job", "main", common.FormatTimeInSec(1797970200), "137", "false"},
		{cluster, ns, "unowned-job", "Job", "main", common.FormatTimeInSec(1797969000), "1", "true"},
		{cluster, ns, "unowned-job", "Job", "main", common.FormatTimeInSec(1797969100), "1", "true"},
		{cluster, ns, "vpa", "Deployment", "main", common.FormatTimeInSec(1797968259), "255", "true"},
	}
	if len(rows) != len(want) {
		t.Fatalf("got %d CSV rows %v, want %d rows %v", len(rows), rows, len(want), want)
	}
	for i := range want {
		if strings.Join(rows[i], ",") != strings.Join(want[i], ",") {
			t.Errorf("row %d = %v, want %v", i, rows[i], want[i])
		}
	}
}

func TestEventQueriesPromQL(t *testing.T) {
	promtool, err := exec.LookPath("promtool")
	if err != nil {
		t.Skip("promtool is required for PromQL evaluation")
	}
	isolateOwnerships(t)
	passes := buildEventQueryPasses(time.Hour)
	clauses := make(map[string]*queryProcessorBuilder)
	buildGroupClause(clauses, true, directlyOwnedGroupClause, false)
	var directClause string
	for c := range clauses {
		directClause = c
	}

	q1 := strings.ReplaceAll(passes[passLastTerminated].baseQuery+directClause, "[*2:*1]", "[40s:20s]")
	q2 := strings.ReplaceAll(passes[passStateTerminated].baseQuery+directClause, "[*2:*1]", "[40s:20s]")
	q3 := strings.ReplaceAll(passes[passSingleProcessOom].baseQuery+directClause, "[*2:*1]", "[40s:20s]")
	q1Step38 := strings.ReplaceAll(passes[passLastTerminated].baseQuery+directClause, "[*2:*1]", "[76s:38s]")
	q3Step38 := strings.ReplaceAll(passes[passSingleProcessOom].baseQuery+directClause, "[*2:*1]", "[76s:38s]")

	tests := map[string]any{
		"evaluation_interval": "1s",
		"tests": []map[string]any{
			{
				// Unaligned subquery step regression (38s step evaluated at t=80s, 118s — 4s past multiples 76s, 114s):
				// 1) Pass 3: oom transitions 0 (at t=60s) -> 1 (at t=78s, between aligned 76s and eval 80s).
				//    Must NOT fire at t=80s (where subquery only saw [76s: 0]) and MUST fire once at t=118s ([76s: 0, 114s: 1]).
				// 2) Pass 1: last_terminated_timestamp transitions 70 (at t=60s) -> 78 (at t=78s, between aligned 76s and eval 80s).
				//    Must emit ts=70 at t=80s and ts=78 at t=118s (not duplicate ts=78 at both steps).
				"interval": "1s",
				"input_series": []map[string]any{
					{"series": `container_oom_events_total{namespace="ns",pod="unaligned-oom",container="app",id="/kubepods/p1/c1",name="c1"}`, "values": `_x60 0x18 1x50`},
					{"series": `kube_pod_start_time{namespace="ns",pod="unaligned-oom",uid="u-uo"}`, "values": `_x55 55x75`},
					{"series": `kube_pod_owner{namespace="ns",pod="unaligned-oom",uid="u-uo",owner_kind="Job",owner_name="unaligned-job"}`, "values": `_x55 1x75`},

					{"series": `kube_pod_container_status_restarts_total{namespace="ns",pod="unaligned-rst",uid="u-ur",container="app"}`, "values": `_x60 1x18 2x50`},
					{"series": `kube_pod_container_status_last_terminated_timestamp{namespace="ns",pod="unaligned-rst",uid="u-ur",container="app"}`, "values": `_x60 70x18 78x50`},
					{"series": `kube_pod_container_status_last_terminated_exitcode{namespace="ns",pod="unaligned-rst",uid="u-ur",container="app"}`, "values": `_x60 42x18 137x50`},
					{"series": `kube_pod_container_status_last_terminated_reason{namespace="ns",pod="unaligned-rst",uid="u-ur",container="app",reason="OOMKilled"}`, "values": `_x60 1x18 1x50`},
					{"series": `kube_pod_start_time{namespace="ns",pod="unaligned-rst",uid="u-ur"}`, "values": `_x55 55x75`},
					{"series": `kube_pod_owner{namespace="ns",pod="unaligned-rst",uid="u-ur",owner_kind="Job",owner_name="unaligned-job"}`, "values": `_x55 1x75`},
				},
				"promql_expr_test": []map[string]any{
					{"expr": q3Step38, "eval_time": "80s", "exp_samples": []any{}},
					{
						"expr":      q3Step38,
						"eval_time": "118s",
						"exp_samples": []map[string]any{{
							"labels": `{namespace="ns",pod="unaligned-oom",container="app",owner_kind="Job",owner_name="unaligned-job"}`,
							"value":  1.6371,
						}},
					},
					{
						"expr":      q1Step38,
						"eval_time": "80s",
						"exp_samples": []map[string]any{{
							"labels": `{namespace="ns",pod="unaligned-rst",uid="u-ur",container="app",owner_kind="Job",owner_name="unaligned-job"}`,
							"value":  70.5421, // ts=70, exitCode=42, childOomHint=true
						}},
					},
					{
						"expr":      q1Step38,
						"eval_time": "118s",
						"exp_samples": []map[string]any{{
							"labels": `{namespace="ns",pod="unaligned-rst",uid="u-ur",container="app",owner_kind="Job",owner_name="unaligned-job"}`,
							"value":  78.637, // ts=78, exitCode=137, no childOomHint
						}},
					},
				},
			},
			{
				// Irregular scrape jitter: scrapes at t=19s (0) and t=41s (1), straddling [20s, 40s].
				"interval": "1s",
				"input_series": []map[string]any{
					{"series": `kube_pod_container_status_restarts_total{namespace="ns",pod="jitter-pod",uid="u1",container="app"}`, "values": `_x19 0 _x21 1 _x18 1 _x19 1`},
					{"series": `kube_pod_container_status_last_terminated_timestamp{namespace="ns",pod="jitter-pod",uid="u1",container="app"}`, "values": `_x19 1700000005 _x21 1700000030 _x18 1700000030 _x19 1700000030`},
					{"series": `kube_pod_container_status_last_terminated_exitcode{namespace="ns",pod="jitter-pod",uid="u1",container="app"}`, "values": `_x19 1 _x21 42 _x18 42 _x19 42`},
					{"series": `kube_pod_owner{namespace="ns",pod="jitter-pod",uid="u1",owner_kind="Job",owner_name="jitter-job"}`, "values": `_x19 1 _x21 1 _x18 1 _x19 1`},
				},
				"promql_expr_test": []map[string]any{
					{"expr": q1, "eval_time": "40s", "exp_samples": []any{}},
					{
						"expr":      q1,
						"eval_time": "60s",
						"exp_samples": []map[string]any{{
							"labels": `{namespace="ns",pod="jitter-pod",uid="u1",container="app",owner_kind="Job",owner_name="jitter-job"}`,
							"value":  1700000030.542,
						}},
					},
					{"expr": q1, "eval_time": "80s", "exp_samples": []any{}},
				},
			},
			{
				// 20s scrape interval covering restartPolicy Never (unowned Job), OnFailure timing cases, and singleProcessOOMKill.
				"interval": "20s",
				"input_series": []map[string]any{
					// never-err: OpenShift-style (only terminated_reason, no status_terminated, kube_pod_start_time), runs <20s.
					{"series": `kube_pod_container_status_terminated_reason{namespace="ns",pod="never-err",uid="u-ne",container="job",reason="Error"}`, "values": `_ 1 1 1 1`},
					{"series": `kube_pod_owner{namespace="ns",pod="never-err",uid="u-ne",owner_kind="Job",owner_name="unowned-job"}`, "values": `_ 1 1 1 1`},

					// never-oom & never-ok: OOMKilled (137, phase=Failed) and Completed (0) at t=40s; never-old already terminated at t=0s.
					// child-oom-ok: singleProcessOOMKill child OOM + PID 1 exits 0 -> reason=OOMKilled AND phase=Succeeded (1.5001).
					{"series": `kube_pod_container_status_terminated_reason{namespace="ns",pod="never-oom",uid="u-no",container="job",reason="OOMKilled"}`, "values": `_ _ 1 1 1`},
					{"series": `kube_pod_status_phase{namespace="ns",pod="never-oom",uid="u-no",phase="Failed"}`, "values": `_ _ 1 1 1`},
					{"series": `kube_pod_owner{namespace="ns",pod="never-oom",uid="u-no",owner_kind="Job",owner_name="unowned-job"}`, "values": `_ 1 1 1 1`},
					{"series": `kube_pod_container_status_terminated_reason{namespace="ns",pod="child-oom-ok",uid="u-cok",container="job",reason="OOMKilled"}`, "values": `_ _ 1 1 1`},
					{"series": `kube_pod_status_phase{namespace="ns",pod="child-oom-ok",uid="u-cok",phase="Succeeded"}`, "values": `_ _ 1 1 1`},
					{"series": `kube_pod_owner{namespace="ns",pod="child-oom-ok",uid="u-cok",owner_kind="Job",owner_name="child-oom-job"}`, "values": `_ 1 1 1 1`},
					{"series": `kube_pod_container_status_terminated_reason{namespace="ns",pod="never-ok",uid="u-ok",container="job",reason="Completed"}`, "values": `_ _ 1 1 1`},
					{"series": `kube_pod_owner{namespace="ns",pod="never-ok",uid="u-ok",owner_kind="Job",owner_name="unowned-job"}`, "values": `_ 1 1 1 1`},
					{"series": `kube_pod_container_status_terminated_reason{namespace="ns",pod="never-old",uid="u-old",container="job",reason="Completed"}`, "values": `1 1 1 1 1`},
					{"series": `kube_pod_owner{namespace="ns",pod="never-old",uid="u-old",owner_kind="Job",owner_name="unowned-job"}`, "values": `1 1 1 1 1`},

					// onfail-fast: crashes twice before first scrape (t=20s has restarts=2), using OpenShift kube_pod_start_time, then completes at t=60s.
					{"series": `kube_pod_container_status_restarts_total{namespace="ns",pod="onfail-fast",uid="u-of",container="job"}`, "values": `_ 2 2 2 2`},
					{"series": `kube_pod_container_status_last_terminated_timestamp{namespace="ns",pod="onfail-fast",uid="u-of",container="job"}`, "values": `_ 15 15 15 15`},
					{"series": `kube_pod_container_status_last_terminated_exitcode{namespace="ns",pod="onfail-fast",uid="u-of",container="job"}`, "values": `_ 2 2 2 2`},
					{"series": `kube_pod_start_time{namespace="ns",pod="onfail-fast",uid="u-of"}`, "values": `_ 5 5 5 5`},
					{"series": `kube_pod_container_status_terminated_reason{namespace="ns",pod="onfail-fast",uid="u-of",container="job",reason="Completed"}`, "values": `_ _ _ 1 1`},
					{"series": `kube_pod_owner{namespace="ns",pod="onfail-fast",uid="u-of",owner_kind="Job",owner_name="onfail-job"}`, "values": `_ 1 1 1 1`},

					// onfail-crashloop: 1st crash at t=20s (exitCode=1, reason=OOMKilled -> childOomHint!), 2nd crash at t=40s (exitCode=137, reason=OOMKilled -> no childOomHint).
					{"series": `kube_pod_container_status_restarts_total{namespace="ns",pod="onfail-crashloop",uid="u-cl",container="job"}`, "values": `_ 1 1 stale stale`},
					{"series": `kube_pod_container_status_last_terminated_timestamp{namespace="ns",pod="onfail-crashloop",uid="u-cl",container="job"}`, "values": `_ 12 37 stale stale`},
					{"series": `kube_pod_container_status_last_terminated_exitcode{namespace="ns",pod="onfail-crashloop",uid="u-cl",container="job"}`, "values": `_ 1 137 stale stale`},
					{"series": `kube_pod_container_status_last_terminated_reason{namespace="ns",pod="onfail-crashloop",uid="u-cl",container="job",reason="OOMKilled"}`, "values": `_ 1 1 stale stale`},
					{"series": `kube_pod_created{namespace="ns",pod="onfail-crashloop",uid="u-cl"}`, "values": `_ 3 3 stale stale`},
					{"series": `kube_pod_owner{namespace="ns",pod="onfail-crashloop",uid="u-cl",owner_kind="Job",owner_name="onfail-job"}`, "values": `_ 1 1 stale stale`},

					// singleProcessOOMKill: child OOM kill at t=40s while pod-slice (container="") and CRI-O pause (container="POD") are ignored.
					{"series": `container_oom_events_total{namespace="ns",pod="sup-pod",container="worker",id="/kubepods/p1/c1",name="c1"}`, "values": `0 0 1 1 1`},
					{"series": `container_oom_events_total{namespace="ns",pod="sup-pod",container="",id="/kubepods/p1"}`, "values": `0 0 1 1 1`},
					{"series": `container_oom_events_total{namespace="ns",pod="sup-pod",container="POD",id="/kubepods/p1/pause",name="pause"}`, "values": `0 0 1 1 1`},
					{"series": `kube_pod_owner{namespace="ns",pod="sup-pod",uid="u-sup",owner_kind="Job",owner_name="sup-job"}`, "values": `1 1 1 1 1`},
				},
				"promql_expr_test": []map[string]any{
					{
						"expr":      q2,
						"eval_time": "20s",
						"exp_samples": []map[string]any{{
							"labels": `{namespace="ns",pod="never-err",uid="u-ne",container="job",owner_kind="Job",owner_name="unowned-job"}`,
							"value":  1.501,
						}},
					},
					{
						"expr":      q2,
						"eval_time": "40s",
						"exp_samples": []map[string]any{
							{
								"labels": `{namespace="ns",pod="never-oom",uid="u-no",container="job",owner_kind="Job",owner_name="unowned-job"}`,
								"value":  1.637,
							},
							{
								"labels": `{namespace="ns",pod="child-oom-ok",uid="u-cok",container="job",owner_kind="Job",owner_name="child-oom-job"}`,
								"value":  1.5001,
							},
							{
								"labels": `{namespace="ns",pod="never-ok",uid="u-ok",container="job",owner_kind="Job",owner_name="unowned-job"}`,
								"value":  1.5,
							},
						},
					},
					{
						"expr":      q2,
						"eval_time": "60s",
						"exp_samples": []map[string]any{{
							"labels": `{namespace="ns",pod="onfail-fast",uid="u-of",container="job",owner_kind="Job",owner_name="onfail-job"}`,
							"value":  1.5,
						}},
					},
					{
						"expr":      q1,
						"eval_time": "20s",
						"exp_samples": []map[string]any{
							{
								"labels": `{namespace="ns",pod="onfail-fast",uid="u-of",container="job",owner_kind="Job",owner_name="onfail-job"}`,
								"value":  30.502, // count=2 * ts=15 + 0.002 + 0.5
							},
							{
								"labels": `{namespace="ns",pod="onfail-crashloop",uid="u-cl",container="job",owner_kind="Job",owner_name="onfail-job"}`,
								"value":  12.5011, // count=1 * ts=12 + 0.001 + 0.0001 (childOomHint) + 0.5
							},
						},
					},
					{
						"expr":      q1,
						"eval_time": "40s",
						"exp_samples": []map[string]any{{
							"labels": `{namespace="ns",pod="onfail-crashloop",uid="u-cl",container="job",owner_kind="Job",owner_name="onfail-job"}`,
							"value":  37.637, // CrashLoopBackOff OOMKill caught before restarts_total increments!
						}},
					},
					{
						"expr":      q3,
						"eval_time": "40s",
						"exp_samples": []map[string]any{{
							"labels": `{namespace="ns",pod="sup-pod",container="worker",owner_kind="Job",owner_name="sup-job"}`,
							"value":  1.6371,
						}},
					},
				},
			},
		},
	}

	data, err := yaml.Marshal(tests)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "events.yml")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command(promtool, "test", "rules", path).CombinedOutput(); err != nil {
		t.Fatalf("promtool:\n%s\nerr: %v\nq1=%s\nq2=%s\nq3=%s", fmt.Sprintf("%s", output), err, q1, q2, q3)
	}
}
