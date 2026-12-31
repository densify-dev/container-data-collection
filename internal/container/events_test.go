package container

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/densify-dev/container-data-collection/internal/common"
	v1 "github.com/prometheus/client_golang/api/prometheus/v1"
	"github.com/prometheus/common/model"
	"gopkg.in/yaml.v3"
)

func adjustEventQueryForTest(query string, ksmSi, cadvisorSi time.Duration) (string, time.Duration) {
	return common.AdjustQueryIntervals(query, func(metricName string) time.Duration {
		if strings.HasPrefix(metricName, "container_") {
			return cadvisorSi
		}
		return ksmSi
	})
}

func TestEventQueriesAreSingleLineAndAdjustable(t *testing.T) {
	isolateOwnerships(t)
	detectedOwnershipTypes[common.ReplicaSet] = map[string]map[string]bool{"c": {common.Deployment: true}}
	detectedOwnershipTypes[common.Job] = map[string]map[string]bool{"c": {common.CronJob: true}}
	detectedOwnershipTypes[common.ReplicationController] = map[string]map[string]bool{"c": {common.DeploymentConfig: true}}

	warnQ := warnMissingLastTerminatedTimestampQuery(time.Hour)
	if strings.ContainsAny(warnQ, "\r\n") {
		t.Fatalf("warnMissingLastTerminatedTimestampQuery contains newline: %q", warnQ)
	}

	passes := buildEventQueryPasses(time.Hour)
	if len(passes) != 3 {
		t.Fatalf("len(passes) = %d, want 3", len(passes))
	}
	clauses := buildGroupClauses(common.Event)
	if len(clauses) != 5 {
		t.Fatalf("len(clauses) = %d, want 5", len(clauses))
	}
	rawKsmRe := regexp.MustCompile(`kube_[a-zA-Z0-9_:]*\{[^}]*\}`)
	for _, pass := range passes {
		if strings.ContainsAny(pass.baseQuery, "\r\n") {
			t.Fatalf("pass %d baseQuery contains newline: %q", pass.kind, pass.baseQuery)
		}
		for clause := range clauses {
			q := pass.query(clause)
			if strings.ContainsAny(q, "\r\n") {
				t.Fatalf("pass %d full query contains newline: %q", pass.kind, q)
			}
			// Verify GMP adjustment wraps every kube_* selector (including Pass 2's nested trigger)
			// and interval rewriting expands every [*N:*M] multiplier with mixed KSM/cAdvisor intervals.
			gmpQ := common.GmpQueryAdjuster(q)
			for _, idx := range rawKsmRe.FindAllStringIndex(gmpQ, -1) {
				prefix := gmpQ[:idx[0]]
				if !strings.HasSuffix(prefix, "label_replace(label_replace(") {
					t.Fatalf("pass %d GMP query left unwrapped KSM selector at %q in %q", pass.kind, gmpQ[idx[0]:idx[1]], gmpQ)
				}
			}
			adjQ, si := adjustEventQueryForTest(gmpQ, 2*time.Minute, time.Minute)
			if strings.Contains(adjQ, "[*") || strings.Contains(adjQ, ":*") {
				t.Fatalf("pass %d adjusted query still contains multiplier: %q", pass.kind, adjQ)
			}
			wantSi := 2 * time.Minute
			if pass.kind == passSingleProcessOom {
				wantSi = time.Minute
			}
			if si != wantSi {
				t.Fatalf("pass %d scrape interval = %v, want %v", pass.kind, si, wantSi)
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
	ev, ok := peep.decode(&model.SamplePair{
		Timestamp: model.TimeFromUnix(1798001820),
		Value:     model.SampleValue(float64(ts1) + 0.137 + fractionOffset),
	})
	if !ok || ev.time != model.TimeFromUnix(ts1) || ev.exitCode != 137 || !ev.isPid1 || ev.count != 1 {
		t.Fatalf("single exact event = (%+v, %v), want ts=%d 137,true count=1", ev, ok, ts1)
	}

	// Exact Unix timestamp with count = 2 and exitCode = 255, isPid1 = true.
	ev, ok = peep.decode(&model.SamplePair{
		Timestamp: model.TimeFromUnix(1798001820),
		Value:     model.SampleValue(float64(2*ts1) + 0.255 + fractionOffset),
	})
	if !ok || ev.time != model.TimeFromUnix(ts1) || ev.exitCode != 255 || !ev.isPid1 || ev.count != 2 {
		t.Fatalf("multi-restart exact event = (%+v, %v), want ts=%d 255,true count=2", ev, ok, ts1)
	}

	// Small (+2s) worker-node NTP clock skew past End must still unpack count=1 (not Ceil->2).
	skewTs := end.Unix() + 2
	ev, ok = peep.decode(&model.SamplePair{
		Timestamp: model.TimeFromUnix(end.Unix()),
		Value:     model.SampleValue(float64(skewTs) + 0.001 + fractionOffset),
	})
	if !ok || ev.time != model.TimeFromUnix(skewTs) || ev.exitCode != 1 || !ev.isPid1 || ev.count != 1 {
		t.Fatalf("clock-skewed event = (%+v, %v), want ts=%d 1,true count=1", ev, ok, skewTs)
	}

	// Boundary exit 30s before Start (first scraped just after Start) is kept (within 5m grace).
	boundaryTs := start.Unix() - 30
	ev, ok = peep.decode(&model.SamplePair{
		Timestamp: model.TimeFromUnix(start.Unix() + 20),
		Value:     model.SampleValue(float64(boundaryTs) + 0.002 + fractionOffset),
	})
	if !ok || ev.time != model.TimeFromUnix(boundaryTs) || ev.exitCode != 2 || !ev.isPid1 || ev.count != 1 {
		t.Fatalf("boundary event = (%+v, %v), want ts=%d 2,true count=1", ev, ok, boundaryTs)
	}

	// Stale historical timestamp (hours before Start, e.g., after >5m KSM outage) is rejected.
	staleTs := start.Add(-2 * time.Hour).Unix()
	if got, valid := peep.decode(&model.SamplePair{
		Timestamp: model.TimeFromUnix(1798001820),
		Value:     model.SampleValue(float64(staleTs) + 0.001 + fractionOffset),
	}); valid {
		t.Fatalf("stale event should be rejected, got %+v", got)
	}

	// Step-timestamp events (Query 2 State.Terminated & Query 3 singleProcessOOMKill, including clamped 100).
	stepTime := model.TimeFromUnix(1798002000)
	if ev, ok = peep.decode(&model.SamplePair{Timestamp: stepTime, Value: 1.5}); !ok || ev.time != stepTime || ev.exitCode != 0 || !ev.isPid1 || ev.count != 1 {
		t.Fatalf("Query 2 Completed = (%+v, %v), want 0,true", ev, ok)
	}
	if ev, ok = peep.decode(&model.SamplePair{Timestamp: stepTime, Value: 100.6371}); !ok || ev.time != stepTime || ev.exitCode != 137 || ev.isPid1 || ev.count != 100 {
		t.Fatalf("Query 3 clamped child OOM = (%+v, %v), want 137,false count=100", ev, ok)
	}
	if got, valid := peep.decode(&model.SamplePair{Timestamp: stepTime, Value: 150.6371}); valid {
		t.Fatalf("unclamped >100 step count must be treated as out-of-range timestamp, got %+v", got)
	}
	if got, valid := peep.decode(&model.SamplePair{Timestamp: stepTime, Value: model.SampleValue(math.NaN())}); valid {
		t.Fatalf("NaN sample should return false, got %+v", got)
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
		ownershipSample(ns, "pod", "job-deadline-pod", "Job", "deadline-job"),
		ownershipSample(ns, "pod", "multi-ctr-pod", "Job", "multi-ctr-job"),
		ownershipSample(ns, "pod", "oom-group-pod", "Job", "oom-group-job"),
		ownershipSample(ns, "pod", "early-child-oom-pod", "Job", "early-child-oom-job"),
		ownershipSample(ns, "pod", "sigkill-137-pod", "Job", "sigkill-137-job"),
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
		containerSample(ns, "job-deadline-pod"),
		containerSample(ns, "multi-ctr-pod"),
		containerSample(ns, "oom-group-pod"),
		containerSample(ns, "early-child-oom-pod"),
		containerSample(ns, "sigkill-137-pod"),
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
	// 3) job-deadline-pod crashes at T_exact=1797968600 with exitCode=2, then permanently fails (phase=Failed) 30s later -> BOTH kept!
	// 4) early-child-oom-pod has 3 child OOM kills at 1797969770 (230s BEFORE Pass 1 137 OOM exit at T_exact=1797970000) -> 3 child OOMs KEPT, +40s group sweep SUPPRESSED!
	// 5) sigkill-137-pod exits 137 with reason!="OOMKilled" (aux 0.0001 -> nonOom) at T_exact=1797970100 -> Pass 3 child OOM at 1797970110 KEPT!
	// 6) child-oom-err-pod exits with 42 after a child OOMKill caught by Pass 3 10s earlier -> BOTH events kept (42 != 137)!
	// 7) child-oom-restart-fast-pod exits with 42 + last_terminated_reason="OOMKilled" (childOomHint), cAdvisor missed it -> BOTH events emitted!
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
			Metric: model.Metric{"namespace": ns, "pod": "job-deadline-pod", "uid": "u-dl", "container": "main", "owner_kind": "Job", "owner_name": "deadline-job"},
			Values: []model.SamplePair{
				{Timestamp: model.TimeFromUnix(1797968640), Value: model.SampleValue(1797968600.0 + 0.002 + fractionOffset)},
			},
		},
		{
			Metric: model.Metric{"namespace": ns, "pod": "early-child-oom-pod", "uid": "u-eco", "container": "main", "owner_kind": "Job", "owner_name": "early-child-oom-job"},
			Values: []model.SamplePair{
				{Timestamp: model.TimeFromUnix(1797970040), Value: model.SampleValue(1797970000.0 + 0.137 + fractionOffset)},
			},
		},
		{
			Metric: model.Metric{"namespace": ns, "pod": "sigkill-137-pod", "uid": "u-sk", "container": "main", "owner_kind": "Job", "owner_name": "sigkill-137-job"},
			Values: []model.SamplePair{
				{Timestamp: model.TimeFromUnix(1797970120), Value: model.SampleValue(1797970100.0 + 0.137 + auxiliaryFlagFraction + fractionOffset)},
			},
		},
		{
			Metric: model.Metric{"namespace": ns, "pod": "child-oom-err-pod", "uid": "u-ce", "container": "main", "owner_kind": "Job", "owner_name": "child-oom-err-job"},
			Values: []model.SamplePair{
				{Timestamp: model.TimeFromUnix(1797970400), Value: model.SampleValue(1797970310.0 + 0.042 + auxiliaryFlagFraction + fractionOffset)},
			},
		},
		{
			Metric: model.Metric{"namespace": ns, "pod": "child-oom-restart-fast-pod", "uid": "u-crf", "container": "main", "owner_kind": "Job", "owner_name": "child-oom-restart-fast-job"},
			Values: []model.SamplePair{
				{Timestamp: model.TimeFromUnix(1797970500), Value: model.SampleValue(1797970450.0 + 0.042 + auxiliaryFlagFraction + fractionOffset)},
			},
		},
	}, directProc, peep)

	// Pass 2 (State.Terminated):
	// 1) vpa-pod transient pre-restart State.Terminated (phase=Running -> 1.501) at T_step=1797968280 (+21s) -> MUST BE SUPPRESSED!
	// 2) job-onfail-pod rapid retry succeeds (Completed -> mappedCode=0) at T_step=1797968360 (+60s) -> MUST BE KEPT;
	//    post-outage replay at T_step=1797969500 (>15 scrapes later) -> MUST BE SUPPRESSED!
	// 3) job-deadline-pod distinct final failure (phase=Failed -> 1.5011) at T_step=1797968630 (+30s) -> MUST BE KEPT!
	// 4) multi-ctr-pod container finishes with Error while sibling still runs (phase=Running -> 1.501) at T_step=1797969200,
	//    then pod flips to Failed at T_step=1797969300 (1.5011) with no Pass 1 restart -> MUST EMIT ONLY ONCE!
	// 5) job-never-pod & job-never-pod-2 unowned Job fail out of chronological order -> MUST BE SORTED CHRONOLOGICALLY!
	// 6) oom-group-pod unowned Job OOMKilled (phase=Failed -> 1.6371) at T_step=1797969600 -> MUST BE KEPT as 137,true;
	//    post-outage replay at T_step=1797970600 -> MUST BE SUPPRESSED!
	// 7) child-oom-ok-pod terminated with reason="OOMKilled" + phase="Succeeded" (1.5001 -> 0,true + childOomHint) 10s after Pass 3 OOM -> BOTH kept!
	// 8) child-oom-fast-pod terminated with reason="OOMKilled" + phase="Succeeded" (1.5001 -> 0,true + childOomHint), cAdvisor missed it -> synthesizes 137,false + 0,true!
	acc.addMatrix(cluster, passStateTerminated, model.Matrix{
		{
			Metric: model.Metric{"namespace": ns, "pod": "vpa-pod", "uid": "u-vpa", "container": "main", "owner_kind": "Deployment", "owner_name": "vpa"},
			Values: []model.SamplePair{{Timestamp: model.TimeFromUnix(1797968280), Value: 1.501}},
		},
	}, rsProc, peep)
	acc.addMatrix(cluster, passStateTerminated, model.Matrix{
		{
			Metric: model.Metric{"namespace": ns, "pod": "job-onfail-pod", "uid": "u-of", "container": "main", "owner_kind": "Job", "owner_name": "onfail-job"},
			Values: []model.SamplePair{
				{Timestamp: model.TimeFromUnix(1797968360), Value: 1.5},
				{Timestamp: model.TimeFromUnix(1797969500), Value: 1.5},
			},
		},
		{
			Metric: model.Metric{"namespace": ns, "pod": "job-deadline-pod", "uid": "u-dl", "container": "main", "owner_kind": "Job", "owner_name": "deadline-job"},
			Values: []model.SamplePair{{Timestamp: model.TimeFromUnix(1797968630), Value: 1.5011}},
		},
		{
			Metric: model.Metric{"namespace": ns, "pod": "multi-ctr-pod", "uid": "u-mc", "container": "main", "owner_kind": "Job", "owner_name": "multi-ctr-job"},
			Values: []model.SamplePair{
				{Timestamp: model.TimeFromUnix(1797969200), Value: 1.501},
				{Timestamp: model.TimeFromUnix(1797969300), Value: 1.5011},
			},
		},
		{
			Metric: model.Metric{"namespace": ns, "pod": "job-never-pod-2", "uid": "u-nev-2", "container": "main", "owner_kind": "Job", "owner_name": "unowned-job"},
			Values: []model.SamplePair{{Timestamp: model.TimeFromUnix(1797969100), Value: 1.5011}},
		},
		{
			Metric: model.Metric{"namespace": ns, "pod": "job-never-pod", "uid": "u-nev", "container": "main", "owner_kind": "Job", "owner_name": "unowned-job"},
			Values: []model.SamplePair{{Timestamp: model.TimeFromUnix(1797969000), Value: 1.5011}},
		},
		{
			Metric: model.Metric{"namespace": ns, "pod": "oom-group-pod", "uid": "u-og", "container": "main", "owner_kind": "Job", "owner_name": "oom-group-job"},
			Values: []model.SamplePair{
				{Timestamp: model.TimeFromUnix(1797969600), Value: 1.6371},
				{Timestamp: model.TimeFromUnix(1797970600), Value: 1.6371},
			},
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
	// 1) oom-group-pod group sweep (count=5) observed by 60s cAdvisor at 1797969540 (-60s before 120s KSM Pass 2 step) -> MUST BE SUPPRESSED!
	// 2) early-child-oom-pod: 3 child OOM kills at 1797969770 (-230s before Pass 1 137 exit) KEPT;
	//    group OOM scrape at 1797970040 (+40s <= 2*cadvisorSi=120s) SUPPRESSED;
	//    replacement attempt child OOM at 1797970150 (+150s > 2*cadvisorSi=120s, < 2*ksmSi=240s) KEPT!
	// 3) sigkill-137-pod: child OOM kill at 1797970110 (+10s around non-OOM SIGKILL 137) -> MUST BE KEPT!
	// 4) sup-pod true singleProcessOOMKill child kill (count=1) at 1797970200 (no container exit) -> MUST BE KEPT as 137,false!
	// 5) child-oom-ok-pod child kill at 1797970200 (-10s before PID 1 exited 0) -> MUST BE KEPT and covers childOomHint!
	// 6) child-oom-err-pod child kill at 1797970300 (-10s before PID 1 exited 42) -> MUST BE KEPT and covers childOomHint!
	acc.addMatrix(cluster, passSingleProcessOom, model.Matrix{
		{
			Metric: model.Metric{"namespace": ns, "pod": "oom-group-pod", "container": "main", "owner_kind": "Job", "owner_name": "oom-group-job"},
			Values: []model.SamplePair{{Timestamp: model.TimeFromUnix(1797969540), Value: 5.6371}},
		},
		{
			Metric: model.Metric{"namespace": ns, "pod": "early-child-oom-pod", "container": "main", "owner_kind": "Job", "owner_name": "early-child-oom-job"},
			Values: []model.SamplePair{
				{Timestamp: model.TimeFromUnix(1797969770), Value: 3.6371},
				{Timestamp: model.TimeFromUnix(1797970040), Value: 1.6371},
				{Timestamp: model.TimeFromUnix(1797970150), Value: 1.6371},
			},
		},
		{
			Metric: model.Metric{"namespace": ns, "pod": "sigkill-137-pod", "container": "main", "owner_kind": "Job", "owner_name": "sigkill-137-job"},
			Values: []model.SamplePair{{Timestamp: model.TimeFromUnix(1797970110), Value: 1.6371}},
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
		{cluster, ns, "deadline-job", "Job", "main", common.FormatTimeInSec(1797968600), "2", "true"},
		{cluster, ns, "deadline-job", "Job", "main", common.FormatTimeInSec(1797968630), "1", "true"},
		{cluster, ns, "early-child-oom-job", "Job", "main", common.FormatTimeInSec(1797969770), "137", "false"},
		{cluster, ns, "early-child-oom-job", "Job", "main", common.FormatTimeInSec(1797969770), "137", "false"},
		{cluster, ns, "early-child-oom-job", "Job", "main", common.FormatTimeInSec(1797969770), "137", "false"},
		{cluster, ns, "early-child-oom-job", "Job", "main", common.FormatTimeInSec(1797970000), "137", "true"},
		{cluster, ns, "early-child-oom-job", "Job", "main", common.FormatTimeInSec(1797970150), "137", "false"},
		{cluster, ns, "multi-ctr-job", "Job", "main", common.FormatTimeInSec(1797969200), "1", "true"},
		{cluster, ns, "onfail-job", "Job", "main", common.FormatTimeInSec(1797968300), "2", "true"},
		{cluster, ns, "onfail-job", "Job", "main", common.FormatTimeInSec(1797968360), "0", "true"},
		{cluster, ns, "oom-group-job", "Job", "main", common.FormatTimeInSec(1797969600), "137", "true"},
		{cluster, ns, "sigkill-137-job", "Job", "main", common.FormatTimeInSec(1797970100), "137", "true"},
		{cluster, ns, "sigkill-137-job", "Job", "main", common.FormatTimeInSec(1797970110), "137", "false"},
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

func TestPass2ReconcilesChildOomBeforeDeduplication(t *testing.T) {
	processor := &common.QueryProcessor{MetricFields: []model.LabelName{common.Container}}
	peep := &ProcessExitEventProvider{}
	pid1 := model.Metric{"namespace": "ns", "pod": "job-pod", "uid": "u", "container": "worker"}
	cadvisor := model.Metric{"namespace": "ns", "pod": "job-pod", "container": "worker"}
	add := func(acc *clusterEventAccumulator, pass eventPassKind, metric model.Metric, seconds int64, value model.SampleValue) {
		acc.addMatrix("cluster", pass, model.Matrix{{
			Metric: metric,
			Values: []model.SamplePair{{Timestamp: model.TimeFromUnix(seconds), Value: value}},
		}}, processor, peep)
	}
	const firstExit, childKill, succeeded = 1797970360, 1797970300, 1797970700
	acc := newClusterEventAccumulator(2*time.Minute, time.Minute)
	add(acc, passStateTerminated, pid1, firstExit, 1.637)
	add(acc, passStateTerminated, pid1, succeeded, 2.5001)
	add(acc, passSingleProcessOom, cadvisor, childKill, 1.6371)
	events := acc.finalEvents()
	if len(events) != 2 || events[0].ev != (decodedExitEvent{time: model.TimeFromUnix(firstExit), exitCode: 0, isPid1: true, count: 1}) ||
		events[1].ev != (decodedExitEvent{time: model.TimeFromUnix(childKill), exitCode: 137, isPid1: false, count: 1}) {
		t.Fatalf("want corrected PID 1 exit and original child OOM, got %+v", events)
	}

	acc = newClusterEventAccumulator(2*time.Minute, time.Minute)
	add(acc, passStateTerminated, pid1, succeeded, 2.5001)
	if events := acc.finalEvents(); len(events) != 0 {
		t.Fatalf("correction without an original exit must not emit another exit, got %+v", events)
	}

	acc = newClusterEventAccumulator(2*time.Minute, time.Minute)
	add(acc, passLastTerminated, pid1, firstExit+270, firstExit+270+0.501)
	add(acc, passStateTerminated, pid1, firstExit, 1.637)
	add(acc, passStateTerminated, pid1, succeeded, 2.5001)
	events = acc.finalEvents()
	if len(events) != 2 || events[1].ev.exitCode != 137 {
		t.Fatalf("success after a restart must not reclassify an earlier attempt, got %+v", events)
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

	// Use the real common.AdjustQueryIntervals (and common.GmpQueryAdjuster) instead of manual strings.ReplaceAll.
	q1, _ := adjustEventQueryForTest(passes[passLastTerminated].query(directClause), 20*time.Second, 20*time.Second)
	q2, _ := adjustEventQueryForTest(passes[passStateTerminated].query(directClause), 20*time.Second, 20*time.Second)
	q3, _ := adjustEventQueryForTest(passes[passSingleProcessOom].query(directClause), 20*time.Second, 20*time.Second)
	q2Gmp, _ := adjustEventQueryForTest(common.GmpQueryAdjuster(passes[passStateTerminated].query(directClause)), 20*time.Second, 20*time.Second)
	// Emulate Prometheus 2.x closed subquery windows ([t-d, t] includes one extra boundary point vs Prometheus 3.x (t-d, t]).
	q2Prom2 := strings.ReplaceAll(q2, "[5m0s:20s]", "[5m20s:20s]")
	q1Step38, _ := adjustEventQueryForTest(passes[passLastTerminated].query(directClause), 38*time.Second, 38*time.Second)
	q3Step38, _ := adjustEventQueryForTest(passes[passSingleProcessOom].query(directClause), 38*time.Second, 38*time.Second)
	q3Mixed, _ := adjustEventQueryForTest(passes[passSingleProcessOom].query(directClause), 120*time.Second, 60*time.Second)
	q3MixedGmp, _ := adjustEventQueryForTest(common.GmpQueryAdjuster(passes[passSingleProcessOom].query(directClause)), 120*time.Second, 60*time.Second)
	lateMeta := `{namespace="ns",pod="late-meta",container="worker",owner_kind="Job",owner_name="job"}`
	lateOwner := `{namespace="ns",pod="late-owner",container="worker",owner_kind="Job",owner_name="job"}`
	warnQ := warnMissingLastTerminatedTimestampQuery(time.Hour)

	tests := map[string]any{
		"evaluation_interval": "1s",
		"tests": []map[string]any{
			{
				// Unaligned subquery step regression (38s step evaluated at t=80s, 118s — 4s past multiples 76s, 114s):
				"interval": "1s",
				"input_series": []map[string]any{
					{"series": `container_oom_events_total{namespace="ns",pod="unaligned-oom",container="app",id="/kubepods/p1/c1",name="c1"}`, "values": `_x60 0x18 1x50`},
					{"series": `kube_pod_start_time{namespace="ns",pod="unaligned-oom",uid="u-uo"}`, "values": `_x55 55x75`},
					{"series": `kube_pod_owner{namespace="ns",pod="unaligned-oom",uid="u-uo",owner_kind="Job",owner_name="unaligned-job"}`, "values": `_x55 1x75`},

					{"series": `container_oom_events_total{namespace="ns",pod="unaligned-stale",container="app",id="/kubepods/p2/c1",name="c1"}`, "values": `_x38 0 _x36 1 _ stale`},
					{"series": `kube_pod_owner{namespace="ns",pod="unaligned-stale",uid="u-us",owner_kind="Job",owner_name="stale-job"}`, "values": `1x125`},

					{"series": `kube_pod_container_status_restarts_total{namespace="ns",pod="unaligned-rst",uid="u-ur",container="app"}`, "values": `_x60 1x18 2x50`},
					{"series": `kube_pod_container_status_last_terminated_timestamp{namespace="ns",pod="unaligned-rst",uid="u-ur",container="app"}`, "values": `_x60 70x18 78x50`},
					{"series": `kube_pod_container_status_last_terminated_exitcode{namespace="ns",pod="unaligned-rst",uid="u-ur",container="app"}`, "values": `_x60 42x18 137x50`},
					{"series": `kube_pod_container_status_last_terminated_reason{namespace="ns",pod="unaligned-rst",uid="u-ur",container="app",reason="OOMKilled"}`, "values": `_x60 1x18 1x50`},
					{"series": `kube_pod_start_time{namespace="ns",pod="unaligned-rst",uid="u-ur"}`, "values": `_x55 55x75`},
					{"series": `kube_pod_owner{namespace="ns",pod="unaligned-rst",uid="u-ur",owner_kind="Job",owner_name="unaligned-job"}`, "values": `_x55 1x75`},
				},
				"promql_expr_test": []map[string]any{
					{"expr": q3Step38, "eval_time": "80s", "exp_samples": []map[string]any{{
						"labels": `{namespace="ns",pod="unaligned-stale",container="app",owner_kind="Job",owner_name="stale-job"}`,
						"value":  1.6371,
					}}},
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
							"value":  78.637, // ts=78, exitCode=137, OOMKilled -> no auxiliary flag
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
				// 20s scrape interval covering restartPolicy Never, OnFailure timing cases, singleProcessOOMKill,
				// failed KSM/cAdvisor scrapes (G2 / Finding 1), Error->Completed transitions (Finding 2),
				// non-OOM SIGKILL 137 (Finding 4), restarted cgroup in old pod (Finding 7), and >100 clamp (Finding 9).
				"interval": "20s",
				"input_series": []map[string]any{
					// never-err: OpenShift-style (only terminated_reason, no status_terminated), runs <20s.
					{"series": `kube_pod_container_status_terminated_reason{namespace="ns",pod="never-err",uid="u-ne",container="job",reason="Error"}`, "values": `_ 1 1 1 1 1 1 1`},
					{"series": `kube_pod_owner{namespace="ns",pod="never-err",uid="u-ne",owner_kind="Job",owner_name="unowned-job"}`, "values": `_ 1 1 1 1 1 1 1`},

					// never-oom & never-ok: OOMKilled (137, phase=Failed -> 1.6371) and Completed (0) at t=40s.
					// child-oom-ok: singleProcessOOMKill child OOM + PID 1 exits 0 -> reason=OOMKilled AND phase=Succeeded (1.5001).
					{"series": `kube_pod_container_status_terminated_reason{namespace="ns",pod="never-oom",uid="u-no",container="job",reason="OOMKilled"}`, "values": `_ _ 1 1 1 1 1 1`},
					{"series": `kube_pod_status_phase{namespace="ns",pod="never-oom",uid="u-no",phase="Failed"}`, "values": `_ _ 1 1 1 1 1 1`},
					{"series": `kube_pod_owner{namespace="ns",pod="never-oom",uid="u-no",owner_kind="Job",owner_name="unowned-job"}`, "values": `_ 1 1 1 1 1 1 1`},
					{"series": `kube_pod_container_status_terminated_reason{namespace="ns",pod="child-oom-ok",uid="u-cok",container="job",reason="OOMKilled"}`, "values": `_ _ 1 1 1 1 1 1`},
					{"series": `kube_pod_status_phase{namespace="ns",pod="child-oom-ok",uid="u-cok",phase="Succeeded"}`, "values": `_ _ 1 1 1 1 1 1`},
					{"series": `kube_pod_owner{namespace="ns",pod="child-oom-ok",uid="u-cok",owner_kind="Job",owner_name="child-oom-job"}`, "values": `_ 1 1 1 1 1 1 1`},
					{"series": `kube_pod_container_status_terminated_reason{namespace="ns",pod="never-ok",uid="u-ok",container="job",reason="Completed"}`, "values": `_ _ 1 1 1 1 1 1`},
					{"series": `kube_pod_owner{namespace="ns",pod="never-ok",uid="u-ok",owner_kind="Job",owner_name="unowned-job"}`, "values": `_ 1 1 1 1 1 1 1`},

					// Finding 1 / G2: finished pods experiencing 1 failed scrape (at t=80s) and 2 failed scrapes (at t=60s,80s) -> must NOT fire at t=100s!
					{"series": `kube_pod_container_status_terminated_reason{namespace="ns",pod="never-old-gap1",uid="u-old1",container="job",reason="Completed"}`, "values": `1 1 1 1 stale 1 1 1`},
					{"series": `kube_pod_owner{namespace="ns",pod="never-old-gap1",uid="u-old1",owner_kind="Job",owner_name="unowned-job"}`, "values": `1 1 1 1 stale 1 1 1`},
					{"series": `kube_pod_container_status_terminated_reason{namespace="ns",pod="never-old-gap2",uid="u-old2",container="job",reason="OOMKilled"}`, "values": `1 1 1 stale stale 1 1 1`},
					{"series": `kube_pod_owner{namespace="ns",pod="never-old-gap2",uid="u-old2",owner_kind="Job",owner_name="unowned-job"}`, "values": `1 1 1 stale stale 1 1 1`},

					// Finding 2 / G2 & G3: Error in scrape t=120s, Completed in next scrape t=140s (real KSM omits inactive reason series, while status_terminated==1 stays 1) -> must emit BOTH!
					{"series": `kube_pod_container_status_terminated_reason{namespace="ns",pod="err-then-ok",uid="u-eto",container="job",reason="Error"}`, "values": `_ _ _ _ _ _ 1 stale`},
					{"series": `kube_pod_container_status_terminated_reason{namespace="ns",pod="err-then-ok",uid="u-eto",container="job",reason="Completed"}`, "values": `_ _ _ _ _ _ _ 1`},
					{"series": `kube_pod_container_status_terminated{namespace="ns",pod="err-then-ok",uid="u-eto",container="job"}`, "values": `0 0 0 0 0 0 1 1`},
					{"series": `kube_pod_owner{namespace="ns",pod="err-then-ok",uid="u-eto",owner_kind="Job",owner_name="eto-job"}`, "values": `1 1 1 1 1 1 1 1`},

					// G3 (Prometheus 2.x closed-window emulation): Error at t=80s -> Running (stale) at t=100s -> Completed at t=120s across 3 scrapes.
					{"series": `kube_pod_container_status_terminated_reason{namespace="ns",pod="err-run-ok",uid="u-ero",container="job",reason="Error"}`, "values": `_ _ _ _ 1 stale stale stale`},
					{"series": `kube_pod_container_status_terminated_reason{namespace="ns",pod="err-run-ok",uid="u-ero",container="job",reason="Completed"}`, "values": `_ _ _ _ _ _ 1 1`},
					{"series": `kube_pod_container_status_terminated{namespace="ns",pod="err-run-ok",uid="u-ero",container="job"}`, "values": `0 0 0 0 1 0 1 1`},
					{"series": `kube_pod_owner{namespace="ns",pod="err-run-ok",uid="u-ero",owner_kind="Job",owner_name="ero-job"}`, "values": `1 1 1 1 1 1 1 1`},

					// onfail-fast: crashes twice before first scrape (t=20s has restarts=2), then completes at t=60s.
					{"series": `kube_pod_container_status_restarts_total{namespace="ns",pod="onfail-fast",uid="u-of",container="job"}`, "values": `_ 2 2 2 2 2 2 2`},
					{"series": `kube_pod_container_status_last_terminated_timestamp{namespace="ns",pod="onfail-fast",uid="u-of",container="job"}`, "values": `_ 15 15 15 15 15 15 15`},
					{"series": `kube_pod_container_status_last_terminated_exitcode{namespace="ns",pod="onfail-fast",uid="u-of",container="job"}`, "values": `_ 2 2 2 2 2 2 2`},
					{"series": `kube_pod_start_time{namespace="ns",pod="onfail-fast",uid="u-of"}`, "values": `_ 5 5 5 5 5 5 5`},
					{"series": `kube_pod_container_status_terminated_reason{namespace="ns",pod="onfail-fast",uid="u-of",container="job",reason="Completed"}`, "values": `_ _ _ 1 1 1 1 1`},
					{"series": `kube_pod_owner{namespace="ns",pod="onfail-fast",uid="u-of",owner_kind="Job",owner_name="onfail-job"}`, "values": `_ 1 1 1 1 1 1 1`},

					// onfail-crashloop: 1st crash at t=20s (exitCode=1, reason=OOMKilled -> childOomHint!), 2nd crash at t=40s (exitCode=137, reason=OOMKilled -> OOM),
					// 3rd crash at t=60s (exitCode=137, reason=Error==1 -> SIGKILL nonOom 0.0001 flag!).
					{"series": `kube_pod_container_status_restarts_total{namespace="ns",pod="onfail-crashloop",uid="u-cl",container="job"}`, "values": `_ 1 1 2 stale stale stale stale`},
					{"series": `kube_pod_container_status_last_terminated_timestamp{namespace="ns",pod="onfail-crashloop",uid="u-cl",container="job"}`, "values": `_ 12 37 58 stale stale stale stale`},
					{"series": `kube_pod_container_status_last_terminated_exitcode{namespace="ns",pod="onfail-crashloop",uid="u-cl",container="job"}`, "values": `_ 1 137 137 stale stale stale stale`},
					{"series": `kube_pod_container_status_last_terminated_reason{namespace="ns",pod="onfail-crashloop",uid="u-cl",container="job",reason="OOMKilled"}`, "values": `_ 1 1 stale stale stale stale stale`},
					{"series": `kube_pod_container_status_last_terminated_reason{namespace="ns",pod="onfail-crashloop",uid="u-cl",container="job",reason="Error"}`, "values": `_ _ _ 1 stale stale stale stale`},
					{"series": `kube_pod_created{namespace="ns",pod="onfail-crashloop",uid="u-cl"}`, "values": `_ 3 3 3 stale stale stale stale`},
					{"series": `kube_pod_owner{namespace="ns",pod="onfail-crashloop",uid="u-cl",owner_kind="Job",owner_name="onfail-job"}`, "values": `_ 1 1 1 stale stale stale stale`},

					// singleProcessOOMKill: child OOM kill at t=40s, >100 storm (0->150 clamped to 100) at t=60s.
					{"series": `container_oom_events_total{namespace="ns",pod="sup-pod",container="worker",id="/kubepods/p1/c1",name="c1"}`, "values": `0 0 1 1 1 1 1 1`},
					{"series": `container_oom_events_total{namespace="ns",pod="sup-pod",container="",id="/kubepods/p1"}`, "values": `0 0 1 1 1 1 1 1`},
					{"series": `container_oom_events_total{namespace="ns",pod="sup-pod",container="POD",id="/kubepods/p1/pause",name="pause"}`, "values": `0 0 1 1 1 1 1 1`},
					{"series": `kube_pod_owner{namespace="ns",pod="sup-pod",uid="u-sup",owner_kind="Job",owner_name="sup-job"}`, "values": `1 1 1 1 1 1 1 1`},
					{"series": `container_oom_events_total{namespace="ns",pod="storm-pod",container="worker",id="/kubepods/p2/c1",name="c1"}`, "values": `0 0 0 150 150 150 150 150`},
					{"series": `kube_pod_owner{namespace="ns",pod="storm-pod",uid="u-st",owner_kind="Job",owner_name="storm-job"}`, "values": `1 1 1 1 1 1 1 1`},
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
								"value":  1.6371,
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
					// t=100s: recovery after 1 and 2 failed KSM scrapes -> expect NO false replays under both Prom 3.x and Prom 2.x window semantics!
					{"expr": q2, "eval_time": "100s", "exp_samples": []any{}},
					{"expr": q2Prom2, "eval_time": "100s", "exp_samples": []any{}},
					// t=120s & t=140s: Error->Completed and Error->Running->Completed -> expect BOTH under both Prom 3.x and Prom 2.x window semantics!
					{
						"expr":      q2,
						"eval_time": "120s",
						"exp_samples": []map[string]any{
							{
								"labels": `{namespace="ns",pod="err-then-ok",uid="u-eto",container="job",owner_kind="Job",owner_name="eto-job"}`,
								"value":  1.501,
							},
							{
								"labels": `{namespace="ns",pod="err-run-ok",uid="u-ero",container="job",owner_kind="Job",owner_name="ero-job"}`,
								"value":  1.5,
							},
						},
					},
					{
						"expr":      q2Prom2,
						"eval_time": "120s",
						"exp_samples": []map[string]any{
							{
								"labels": `{namespace="ns",pod="err-then-ok",uid="u-eto",container="job",owner_kind="Job",owner_name="eto-job"}`,
								"value":  1.501,
							},
							{
								"labels": `{namespace="ns",pod="err-run-ok",uid="u-ero",container="job",owner_kind="Job",owner_name="ero-job"}`,
								"value":  1.5,
							},
						},
					},
					{
						"expr":      q2,
						"eval_time": "140s",
						"exp_samples": []map[string]any{{
							"labels": `{namespace="ns",pod="err-then-ok",uid="u-eto",container="job",owner_kind="Job",owner_name="eto-job"}`,
							"value":  1.5,
						}},
					},
					{
						"expr":      q2Prom2,
						"eval_time": "140s",
						"exp_samples": []map[string]any{{
							"labels": `{namespace="ns",pod="err-then-ok",uid="u-eto",container="job",owner_kind="Job",owner_name="eto-job"}`,
							"value":  1.5,
						}},
					},
					{
						"expr":      q1,
						"eval_time": "20s",
						"exp_samples": []map[string]any{
							{
								"labels": `{namespace="ns",pod="onfail-fast",uid="u-of",container="job",owner_kind="Job",owner_name="onfail-job"}`,
								"value":  30.502,
							},
							{
								"labels": `{namespace="ns",pod="onfail-crashloop",uid="u-cl",container="job",owner_kind="Job",owner_name="onfail-job"}`,
								"value":  12.5011,
							},
						},
					},
					{
						"expr":      q1,
						"eval_time": "40s",
						"exp_samples": []map[string]any{{
							"labels": `{namespace="ns",pod="onfail-crashloop",uid="u-cl",container="job",owner_kind="Job",owner_name="onfail-job"}`,
							"value":  37.637,
						}},
					},
					{
						"expr":      q1,
						"eval_time": "60s",
						"exp_samples": []map[string]any{{
							"labels": `{namespace="ns",pod="onfail-crashloop",uid="u-cl",container="job",owner_kind="Job",owner_name="onfail-job"}`,
							"value":  58.6371, // SIGKILL 137 with OOMKilled==0 -> carries 0.0001 nonOom flag!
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
					{
						"expr":      q3,
						"eval_time": "60s",
						"exp_samples": []map[string]any{{
							"labels": `{namespace="ns",pod="storm-pod",container="worker",owner_kind="Job",owner_name="storm-job"}`,
							"value":  100.6371,
						}},
					},
				},
			},
			{
				// Round-1 Finding 7 & Round-2 Findings 1-4:
				// - Pass 1: T changes vs unchanged across 1 failed scrape; OOMKilled/137 <-> Error/1 reason transitions without leakage.
				// - Pass 3: OOM increment across 1 failed scrape; 0->1 then stale; first-scrape 1 then stale in young pod;
				//   restarted container cgroup 310s (>300s max backoff, <600s) after last_terminated_timestamp in old pod.
				// - GMP Pass 2 exported_* labels and Finding 5 missing last_terminated_timestamp detector.
				"interval": "20s",
				"input_series": []map[string]any{
					// Round-2 Test 7: restarted container cgroup 310s after last_terminated_timestamp (400s - 90s = 310s) in old pod (start=0):
					{"series": `container_oom_events_total{namespace="ns",pod="old-pod",container="worker",id="/kubepods/p7/c2",name="c2"}`, "values": `_x20 1 1 stale 1`},
					{"series": `kube_pod_container_status_last_terminated_timestamp{namespace="ns",pod="old-pod",uid="u7",container="worker"}`, "values": `_x20 90 90 stale 90`},
					{"series": `kube_pod_start_time{namespace="ns",pod="old-pod",uid="u7"}`, "values": `0x25`},
					{"series": `kube_pod_owner{namespace="ns",pod="old-pod",uid="u7",owner_kind="Job",owner_name="old-job"}`, "values": `1x25`},

					// Round-2 Tests 1 & 2: Pass 1 T changes across 1 failed scrape (p1-gap-chg) vs unchanged (p1-gap-same):
					{"series": `kube_pod_container_status_restarts_total{namespace="ns",pod="p1-gap-chg",uid="ug1",container="c"}`, "values": `1 1 1 1 stale 2 2`},
					{"series": `kube_pod_container_status_last_terminated_timestamp{namespace="ns",pod="p1-gap-chg",uid="ug1",container="c"}`, "values": `5 5 5 5 stale 95 95`},
					{"series": `kube_pod_container_status_last_terminated_exitcode{namespace="ns",pod="p1-gap-chg",uid="ug1",container="c"}`, "values": `1 1 1 1 stale 42 42`},
					{"series": `kube_pod_owner{namespace="ns",pod="p1-gap-chg",uid="ug1",owner_kind="Job",owner_name="p1-gap-job"}`, "values": `1 1 1 1 stale 1 1`},

					{"series": `kube_pod_container_status_restarts_total{namespace="ns",pod="p1-gap-same",uid="ug2",container="c"}`, "values": `1 1 1 1 stale 1 1`},
					{"series": `kube_pod_container_status_last_terminated_timestamp{namespace="ns",pod="p1-gap-same",uid="ug2",container="c"}`, "values": `5 5 5 5 stale 5 5`},
					{"series": `kube_pod_container_status_last_terminated_exitcode{namespace="ns",pod="p1-gap-same",uid="ug2",container="c"}`, "values": `1 1 1 1 stale 1 1`},
					{"series": `kube_pod_owner{namespace="ns",pod="p1-gap-same",uid="ug2",owner_kind="Job",owner_name="p1-gap-job"}`, "values": `1 1 1 1 stale 1 1`},

					// Round-2 Test 3: Pass 1 OOMKilled/137 -> Error/1 and Error/1 -> OOMKilled/137 (must NOT leak auxiliary 0.0001 flag):
					{"series": `kube_pod_container_status_restarts_total{namespace="ns",pod="p1-oom-err",uid="ul1",container="c"}`, "values": `0 1 2 2`},
					{"series": `kube_pod_container_status_last_terminated_timestamp{namespace="ns",pod="p1-oom-err",uid="ul1",container="c"}`, "values": `_ 15 35 35`},
					{"series": `kube_pod_container_status_last_terminated_exitcode{namespace="ns",pod="p1-oom-err",uid="ul1",container="c"}`, "values": `_ 137 1 1`},
					{"series": `kube_pod_container_status_last_terminated_reason{namespace="ns",pod="p1-oom-err",uid="ul1",container="c",reason="OOMKilled"}`, "values": `_ 1 stale stale`},
					{"series": `kube_pod_container_status_last_terminated_reason{namespace="ns",pod="p1-oom-err",uid="ul1",container="c",reason="Error"}`, "values": `_ _ 1 1`},
					{"series": `kube_pod_created{namespace="ns",pod="p1-oom-err",uid="ul1"}`, "values": `0 0 0 0`},
					{"series": `kube_pod_owner{namespace="ns",pod="p1-oom-err",uid="ul1",owner_kind="Job",owner_name="leak-job"}`, "values": `1 1 1 1`},

					{"series": `kube_pod_container_status_restarts_total{namespace="ns",pod="p1-err-oom",uid="ul2",container="c"}`, "values": `0 1 2 2`},
					{"series": `kube_pod_container_status_last_terminated_timestamp{namespace="ns",pod="p1-err-oom",uid="ul2",container="c"}`, "values": `_ 15 35 35`},
					{"series": `kube_pod_container_status_last_terminated_exitcode{namespace="ns",pod="p1-err-oom",uid="ul2",container="c"}`, "values": `_ 1 137 137`},
					{"series": `kube_pod_container_status_last_terminated_reason{namespace="ns",pod="p1-err-oom",uid="ul2",container="c",reason="Error"}`, "values": `_ 1 stale stale`},
					{"series": `kube_pod_container_status_last_terminated_reason{namespace="ns",pod="p1-err-oom",uid="ul2",container="c",reason="OOMKilled"}`, "values": `_ _ 1 1`},
					{"series": `kube_pod_created{namespace="ns",pod="p1-err-oom",uid="ul2"}`, "values": `0 0 0 0`},
					{"series": `kube_pod_owner{namespace="ns",pod="p1-err-oom",uid="ul2",owner_kind="Job",owner_name="leak-job"}`, "values": `1 1 1 1`},

					// Round-2 Tests 4, 5, 6: Pass 3 increment across failed scrape (oom-gap), 0->1 then disappears (oom-die),
					// and first-scrape 1 then disappears in young pod (oom-first-die):
					{"series": `container_oom_events_total{namespace="ns",pod="oom-gap",container="worker",id="/kubepods/pg/c1",name="c1"}`, "values": `0 0 0 0 stale 1 1`},
					{"series": `kube_pod_owner{namespace="ns",pod="oom-gap",uid="uog",owner_kind="Job",owner_name="oom-gap-job"}`, "values": `1 1 1 1 1 1 1`},

					{"series": `container_oom_events_total{namespace="ns",pod="oom-die",container="worker",id="/kubepods/pd/c1",name="c1"}`, "values": `0 0 0 1 stale _ _`},
					{"series": `kube_pod_owner{namespace="ns",pod="oom-die",uid="uod",owner_kind="Job",owner_name="oom-die-job"}`, "values": `1 1 1 1 1 1 1`},

					{"series": `container_oom_events_total{namespace="ns",pod="oom-first-die",container="worker",id="/kubepods/pfd/c1",name="c1"}`, "values": `_ _ _ 1 stale _ _`},
					{"series": `kube_pod_created{namespace="ns",pod="oom-first-die",uid="uofd"}`, "values": `10 10 10 10 10 10 10`},
					{"series": `kube_pod_owner{namespace="ns",pod="oom-first-die",uid="uofd",owner_kind="Job",owner_name="oom-first-die-job"}`, "values": `1 1 1 1 1 1 1`},

					// GMP exported_namespace / exported_pod on Pass 2:
					{"series": `kube_pod_container_status_terminated_reason{namespace="monitoring",pod="ksm-0",exported_namespace="app-ns",exported_pod="gmp-job-pod",uid="u-gmp",container="job",reason="Completed"}`, "values": `_ 1 1`},
					{"series": `kube_pod_owner{namespace="monitoring",pod="ksm-0",exported_namespace="app-ns",exported_pod="gmp-job-pod",uid="u-gmp",owner_kind="Job",owner_name="gmp-job"}`, "values": `1 1 1`},
				},
				"promql_expr_test": []map[string]any{
					// Round-2 Test 3: at t=20s and t=40s, neither transition leaks the previous crash's reason flag!
					{
						"expr":      q1,
						"eval_time": "20s",
						"exp_samples": []map[string]any{
							{
								"labels": `{namespace="ns",pod="p1-oom-err",uid="ul1",container="c",owner_kind="Job",owner_name="leak-job"}`,
								"value":  15.637,
							},
							{
								"labels": `{namespace="ns",pod="p1-err-oom",uid="ul2",container="c",owner_kind="Job",owner_name="leak-job"}`,
								"value":  15.501,
							},
						},
					},
					{
						"expr":      q1,
						"eval_time": "40s",
						"exp_samples": []map[string]any{
							{
								"labels": `{namespace="ns",pod="p1-oom-err",uid="ul1",container="c",owner_kind="Job",owner_name="leak-job"}`,
								"value":  35.501,
							},
							{
								"labels": `{namespace="ns",pod="p1-err-oom",uid="ul2",container="c",owner_kind="Job",owner_name="leak-job"}`,
								"value":  35.637,
							},
						},
					},
					// Round-2 Tests 1 & 2: at t=100s (after stale at 80s), p1-gap-chg fires once and p1-gap-same does NOT fire; t=120s is empty.
					{
						"expr":      q1,
						"eval_time": "100s",
						"exp_samples": []map[string]any{{
							"labels": `{namespace="ns",pod="p1-gap-chg",uid="ug1",container="c",owner_kind="Job",owner_name="p1-gap-job"}`,
							"value":  95.542,
						}},
					},
					{"expr": q1, "eval_time": "120s", "exp_samples": []any{}},
					// Round-2 Tests 5 & 6: at t=60s oom-die and oom-first-die fire once; at t=80s (stale) neither repeats!
					{
						"expr":      q3,
						"eval_time": "60s",
						"exp_samples": []map[string]any{
							{
								"labels": `{namespace="ns",pod="oom-die",container="worker",owner_kind="Job",owner_name="oom-die-job"}`,
								"value":  1.6371,
							},
							{
								"labels": `{namespace="ns",pod="oom-first-die",container="worker",owner_kind="Job",owner_name="oom-first-die-job"}`,
								"value":  1.6371,
							},
						},
					},
					{"expr": q3, "eval_time": "80s", "exp_samples": []any{}},
					// Round-2 Test 4: at t=100s (after stale at 80s), oom-gap fires once; t=120s is empty!
					{
						"expr":      q3,
						"eval_time": "100s",
						"exp_samples": []map[string]any{{
							"labels": `{namespace="ns",pod="oom-gap",container="worker",owner_kind="Job",owner_name="oom-gap-job"}`,
							"value":  1.6371,
						}},
					},
					{"expr": q3, "eval_time": "120s", "exp_samples": []any{}},
					// Round-2 Test 7: at t=400s (310s after last_terminated_timestamp=90), old-pod fires once and does not repeat at 420s or 460s!
					{
						"expr":      q3,
						"eval_time": "400s",
						"exp_samples": []map[string]any{{
							"labels": `{namespace="ns",pod="old-pod",container="worker",owner_kind="Job",owner_name="old-job"}`,
							"value":  1.6371,
						}},
					},
					{"expr": q3, "eval_time": "420s", "exp_samples": []any{}},
					{"expr": q3, "eval_time": "460s", "exp_samples": []any{}},
					{
						"expr":      q2Gmp,
						"eval_time": "20s",
						"exp_samples": []map[string]any{{
							"labels": `{namespace="app-ns",pod="gmp-job-pod",uid="u-gmp",container="job",owner_kind="Job",owner_name="gmp-job"}`,
							"value":  1.5,
						}},
					},
				},
			},
			{
				// PR #25 review regressions:
				// - Pass 1: pod older than 300s whose first-ever restarts jump 0->2 emits count=2 (not 1).
				// - Pass 2: same-reason Terminated(Error)[Running] -> Running -> Terminated(Error)[Failed] within 15 scrapes
				//   emits the terminal failure without replaying across a later scrape gap; Completed sibling container in
				//   a multi-container pod does not re-trigger when another container fails and flips pod phase to Failed.
				"interval": "20s",
				"input_series": []map[string]any{
					{"series": `kube_pod_start_time{namespace="ns",pod="old-multi-rst",uid="uomr"}`, "values": `0x25`},
					{"series": `kube_pod_container_status_restarts_total{namespace="ns",pod="old-multi-rst",uid="uomr",container="app"}`, "values": `0x19 2 2`},
					{"series": `kube_pod_container_status_last_terminated_timestamp{namespace="ns",pod="old-multi-rst",uid="uomr",container="app"}`, "values": `_x20 395 395`},
					{"series": `kube_pod_container_status_last_terminated_exitcode{namespace="ns",pod="old-multi-rst",uid="uomr",container="app"}`, "values": `_x20 137 137`},
					{"series": `kube_pod_owner{namespace="ns",pod="old-multi-rst",uid="uomr",owner_kind="Job",owner_name="old-multi-rst-job"}`, "values": `1x25`},

					{"series": `kube_pod_container_status_terminated_reason{namespace="ns",pod="err-run-err-fail",uid="uere",container="job",reason="Error"}`, "values": `_ _ 1 stale 1 1 stale 1`},
					{"series": `kube_pod_status_phase{namespace="ns",pod="err-run-err-fail",uid="uere",phase="Failed"}`, "values": `_ _ _ _ 1 1 stale 1`},
					{"series": `kube_pod_owner{namespace="ns",pod="err-run-err-fail",uid="uere",owner_kind="Job",owner_name="err-run-err-job"}`, "values": `1x10`},

					{"series": `kube_pod_container_status_terminated_reason{namespace="ns",pod="multi-ok-sibling",uid="umos",container="c1",reason="Completed"}`, "values": `1x10`},
					{"series": `kube_pod_container_status_terminated_reason{namespace="ns",pod="multi-ok-sibling",uid="umos",container="c2",reason="Error"}`, "values": `_ _ _ _ 1 1 stale 1`},
					{"series": `kube_pod_status_phase{namespace="ns",pod="multi-ok-sibling",uid="umos",phase="Failed"}`, "values": `_ _ _ _ 1 1 stale 1`},
					{"series": `kube_pod_owner{namespace="ns",pod="multi-ok-sibling",uid="umos",owner_kind="Job",owner_name="multi-ok-job"}`, "values": `1x10`},
				},
				"promql_expr_test": []map[string]any{
					{
						"expr":      q1,
						"eval_time": "400s",
						"exp_samples": []map[string]any{{
							"labels": `{namespace="ns",pod="old-multi-rst",uid="uomr",container="app",owner_kind="Job",owner_name="old-multi-rst-job"}`,
							"value":  790.637, // count=2 * ts=395 + 0.137 + 0.5
						}},
					},
					{"expr": q1, "eval_time": "420s", "exp_samples": []any{}},
					{
						"expr":      q2,
						"eval_time": "40s",
						"exp_samples": []map[string]any{{
							"labels": `{namespace="ns",pod="err-run-err-fail",uid="uere",container="job",owner_kind="Job",owner_name="err-run-err-job"}`,
							"value":  1.501,
						}},
					},
					{
						"expr":      q2,
						"eval_time": "80s",
						"exp_samples": []map[string]any{
							{
								"labels": `{namespace="ns",pod="err-run-err-fail",uid="uere",container="job",owner_kind="Job",owner_name="err-run-err-job"}`,
								"value":  1.5011,
							},
							{
								"labels": `{namespace="ns",pod="multi-ok-sibling",uid="umos",container="c2",owner_kind="Job",owner_name="multi-ok-job"}`,
								"value":  1.5011,
							},
						},
					},
					{
						"expr":      q2Prom2,
						"eval_time": "80s",
						"exp_samples": []map[string]any{
							{
								"labels": `{namespace="ns",pod="err-run-err-fail",uid="uere",container="job",owner_kind="Job",owner_name="err-run-err-job"}`,
								"value":  1.5011,
							},
							{
								"labels": `{namespace="ns",pod="multi-ok-sibling",uid="umos",container="c2",owner_kind="Job",owner_name="multi-ok-job"}`,
								"value":  1.5011,
							},
						},
					},
					{"expr": q2, "eval_time": "100s", "exp_samples": []any{}},
					{"expr": q2, "eval_time": "140s", "exp_samples": []any{}},
					{"expr": q2Prom2, "eval_time": "140s", "exp_samples": []any{}},
				},
			},
			{
				// An OOMKilled container in a Job can exit 0 before its sibling exits and the pod succeeds.
				"interval": "20s",
				"input_series": []map[string]any{
					{"series": `kube_pod_owner{namespace="ns",pod="oom-sibling",uid="u-s",owner_kind="Job",owner_name="job"}`, "values": `1x8`},
					{"series": `kube_pod_container_status_terminated_reason{namespace="ns",pod="oom-sibling",uid="u-s",container="app",reason="OOMKilled"}`, "values": `_ _ 1x7`},
					{"series": `kube_pod_container_status_terminated_reason{namespace="ns",pod="oom-sibling",uid="u-s",container="sibling",reason="Completed"}`, "values": `_ _ _ _ 1x4`},
					{"series": `kube_pod_status_phase{namespace="ns",pod="oom-sibling",uid="u-s",phase="Succeeded"}`, "values": `0x3 1x4`},
				},
				"promql_expr_test": []map[string]any{
					{"expr": q2, "eval_time": "40s", "exp_samples": []map[string]any{
						{"labels": `{namespace="ns",pod="oom-sibling",uid="u-s",container="app",owner_kind="Job",owner_name="job"}`, "value": 1.637},
					}},
					{"expr": q2, "eval_time": "80s", "exp_samples": []map[string]any{
						{"labels": `{namespace="ns",pod="oom-sibling",uid="u-s",container="app",owner_kind="Job",owner_name="job"}`, "value": 2.5001},
						{"labels": `{namespace="ns",pod="oom-sibling",uid="u-s",container="sibling",owner_kind="Job",owner_name="job"}`, "value": 1.5},
					}},
					{"expr": q2, "eval_time": "100s", "exp_samples": []any{}},
				},
			},
			{
				// cAdvisor sees a positive first sample before the KSM metadata or ownership join is available.
				"interval": "60s",
				"input_series": []map[string]any{
					{"series": `container_oom_events_total{namespace="ns",pod="late-meta",container="worker",id="/kubepods/m/c1",name="c1"}`, "values": `_ 1 1 1 2 2`},
					{"series": `kube_pod_start_time{namespace="ns",pod="late-meta",uid="u-m"}`, "values": `_ _ 15 _ 15`},
					{"series": `kube_pod_owner{namespace="ns",pod="late-meta",uid="u-m",owner_kind="Job",owner_name="job"}`, "values": `_ _ 1 _ 1`},
					{"series": `container_oom_events_total{namespace="ns",pod="late-owner",container="worker",id="/kubepods/o/c1",name="c1"}`, "values": `_ 2 3 3 stale _`},
					{"series": `container_oom_events_total{namespace="ns",pod="late-owner",container="worker",id="/kubepods/o/c2",name="c2"}`, "values": `_ _ _ _ 1 1`},
					{"series": `kube_pod_start_time{namespace="ns",pod="late-owner",uid="u-o"}`, "values": `0 _ 0 _ 0`},
					{"series": `kube_pod_owner{namespace="ns",pod="late-owner",uid="u-o",owner_kind="Job",owner_name="job"}`, "values": `_ _ 1 _ 1`},
				},
				"promql_expr_test": []map[string]any{
					{"expr": q3Mixed, "eval_time": "60s", "exp_samples": []any{}},
					{"expr": q3Mixed, "eval_time": "120s", "exp_samples": []map[string]any{
						{"labels": lateMeta, "value": 1.6371},
						{"labels": lateOwner, "value": 3.6371},
					}},
					{"expr": q3MixedGmp, "eval_time": "120s", "exp_samples": []map[string]any{
						{"labels": lateMeta, "value": 1.6371},
						{"labels": lateOwner, "value": 3.6371},
					}},
					{"expr": q3Mixed, "eval_time": "180s", "exp_samples": []any{}},
					{"expr": q3Mixed, "eval_time": "240s", "exp_samples": []map[string]any{
						{"labels": lateMeta, "value": 1.6371},
						{"labels": lateOwner, "value": 1.6371},
					}},
					{"expr": q3Mixed, "eval_time": "300s", "exp_samples": []any{}},
				},
			},
			{
				// Isolated cluster check for Finding 5 missing last_terminated_timestamp detector:
				// t=0s: restarts_total==0 without last_terminated_timestamp -> no false warning;
				// t=20s: restarts_total>0 without last_terminated_timestamp -> fires warning;
				// t=40s: last_terminated_timestamp present -> no warning.
				"interval": "20s",
				"input_series": []map[string]any{
					{"series": `kube_pod_container_status_restarts_total{namespace="ns",pod="p-warn",uid="uw",container="c"}`, "values": `0 1 1`},
					{"series": `kube_pod_container_status_last_terminated_timestamp{namespace="ns",pod="p-warn",uid="uw",container="c"}`, "values": `_ _ 35`},
				},
				"promql_expr_test": []map[string]any{
					{"expr": warnQ, "eval_time": "0s", "exp_samples": []any{}},
					{"expr": warnQ, "eval_time": "20s", "exp_samples": []map[string]any{{"labels": `{}`, "value": 1}}},
					{"expr": warnQ, "eval_time": "40s", "exp_samples": []any{}},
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
