package container

import (
	"fmt"
	"io"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/densify-dev/container-data-collection/internal/common"
	"github.com/densify-dev/container-data-collection/internal/kubernetes"
	v1 "github.com/prometheus/client_golang/api/prometheus/v1"
	"github.com/prometheus/common/model"
)

const (
	cadvisorOomKillsMetric            = `container_oom_events_total`
	ksmLastTerminatedTimestamp        = `kube_pod_container_status_last_terminated_timestamp`
	ksmLastTerminatedExitCode         = `kube_pod_container_status_last_terminated_exitcode`
	ksmLastTerminatedReason           = `kube_pod_container_status_last_terminated_reason`
	ksmRestartsTotal                  = `kube_pod_container_status_restarts_total`
	ksmTerminated                     = `kube_pod_container_status_terminated`
	ksmTerminatedReason               = `kube_pod_container_status_terminated_reason`
	ksmPodStatusPhase                 = `kube_pod_status_phase`
	ksmPodStartTime                   = `kube_pod_start_time`
	ksmPodCreated                     = `kube_pod_created`
	uidLabel                          = "uid"
	noSingleProcessOomKills           = "no-single-process-oomkills"
	auxiliaryFlagFraction             = 0.0001
	hiddenOomKillFraction             = 0.1371
	minNonZeroExitFraction            = 0.001
	oomKillExitCode                   = 137
	majorSingleProcessOomKill  uint64 = 1
	minorSingleProcessOomKill  uint64 = 32
	exitCodeFactor                    = 1000
	isPid1Factor                      = 10000
	residualFactor                    = isPid1Factor / exitCodeFactor
	fractionOffset                    = 0.5
	maxEventCount                     = 100 // should probably be a single digit, take 100 to be on the safe side
	oomReconciliationMarker           = 2   // Pass 2 has count 1 except for a successful pod's correction.
	gapLookbackMultiplier             = 15
	newPodMaxAgeSeconds        int64  = 300
	restartedCtrMaxAgeSeconds  int64  = 2 * newPodMaxAgeSeconds
	firstOomLookback                  = 5 * time.Minute
	staleEventGrace                   = 5 * time.Minute
	scrapeClockSkewGrace              = time.Minute
	exactExitClockSkew                = 15 * time.Second
	eventMetricName                   = "ExitCode,IsPid1"
)

func excludeSingleProcessOomKills(cluster string, query string) bool {
	return strings.Contains(query, cadvisorOomKillsMetric) &&
		kubernetes.IsKnownBelowVersion(cluster, majorSingleProcessOomKill, minorSingleProcessOomKill)
}

type ProcessExitEventProvider struct {
	PromRange *v1.Range
}

type decodedExitEvent struct {
	time     model.Time
	exitCode int
	isPid1   bool
	count    int
}

// decode unpacks a Prometheus SamplePair (Timestamp and Value) into an event timestamp,
// exit code, isPid1/auxiliary flag, and event count.
//
// As the value is a single float64, it is constructed as follows:
//  1. The integer part of the value is either the event count (<= maxEventCount, using the
//     Prometheus evaluation timestamp), or the exact Unix termination timestamp multiplied by
//     the event count.
//  2. The fractional part of the value is constructed as follows:
//     a) Exit code (0..255) divided by 1,000
//     b) Auxiliary 0.0001 flag (!isPid1 in Pass 3; in Pass 1/2 encodes OOM/terminal-phase hints
//     while CSV output always restores isPid1=true)
//     c) Offset 0.5 so math.Modf() does not underflow the integer part due to float precision
//     d) Sum in the range 0.5000..0.7551
func (peep *ProcessExitEventProvider) decode(value *model.SamplePair) (ev decodedExitEvent, ok bool) {
	if value == nil || !common.IsValidValue(value) {
		return
	}
	i, f := math.Modf(float64(value.Value))
	n := int64(math.Round(i))
	if n <= 0 {
		return
	}
	var t model.Time
	var count int64
	if n <= maxEventCount {
		t = value.Timestamp
		count = n
	} else {
		var refUnix int64
		if peep.PromRange != nil && !peep.PromRange.End.IsZero() {
			refUnix = peep.PromRange.End.Unix()
		}
		if refUnix > 0 {
			count = max(int64(math.Round(float64(n)/float64(refUnix))), 1)
		} else {
			count = 1
		}
		t = model.TimeFromUnix(n / count)
		if peep.PromRange != nil {
			ts := t.Time()
			if (!peep.PromRange.Start.IsZero() && ts.Before(peep.PromRange.Start.Add(-staleEventGrace))) ||
				(!peep.PromRange.End.IsZero() && ts.After(peep.PromRange.End.Add(scrapeClockSkewGrace))) {
				return
			}
		}
	}
	f = (f - fractionOffset) * exitCodeFactor
	exitCode := math.Round(f)
	f = math.Abs(f - exitCode)
	isPid1 := math.Round(f*residualFactor) == 0
	return decodedExitEvent{
		time:     t,
		exitCode: int(exitCode),
		isPid1:   isPid1,
		count:    int(count),
	}, true
}

func (peep *ProcessExitEventProvider) CalculateRange() *v1.Range {
	peep.PromRange = common.TimeRangeForStep(1, common.ApiQueryRange)
	return peep.PromRange
}

type eventPassKind int

const (
	passLastTerminated eventPassKind = iota
	passStateTerminated
	passSingleProcessOom
	numEventPasses
)

type eventQueryPass struct {
	kind      eventPassKind
	baseQuery string
}

func (p eventQueryPass) query(groupClause string) string {
	if p.kind == passSingleProcessOom {
		return makeSingleProcessOomEventQuery(groupClause)
	}
	return p.baseQuery + groupClause
}

func buildEventQueryPasses(interval time.Duration) []eventQueryPass {
	return []eventQueryPass{
		{kind: passLastTerminated, baseQuery: makeRestartEventQuery(int64(interval.Seconds()))},
		{kind: passStateTerminated, baseQuery: makeTerminatedEventQuery()},
		// In Kubernetes >= 1.32, kubelet supports singleProcessOOMKill: true on cgroups v2
		// (https://github.com/kubernetes/kubernetes/pull/126096), allowing child-process OOM kills
		// where PID 1 stays alive without triggering a KSM container exit or restart.
		{kind: passSingleProcessOom},
	}
}

func makeRestartEventQuery(intervalSeconds int64) string {
	intervalSeconds = max(intervalSeconds, newPodMaxAgeSeconds)
	const (
		byCtr = "namespace,pod,uid,container"
		byPod = "namespace,pod,uid"
	)
	lastTermTs := fmt.Sprintf("max by (%s) (%s{})", byCtr, ksmLastTerminatedTimestamp)
	lastTermTsSubq := fmt.Sprintf("(%s)[*2:*1]", lastTermTs)
	lastTermTsGapSubq := fmt.Sprintf("(%s)[*%d:*1]", lastTermTs, gapLookbackMultiplier)
	lastTermTsAligned := fmt.Sprintf("last_over_time(%s)", lastTermTsSubq)
	restarts := fmt.Sprintf("max by (%s) (%s{})", byCtr, ksmRestartsTotal)
	restartsSubq := fmt.Sprintf("(%s)[*2:*1]", restarts)
	restartsGapSubq := fmt.Sprintf("(%s)[*%d:*1]", restarts, gapLookbackMultiplier)
	restartsAligned := fmt.Sprintf("last_over_time(%s)", restartsSubq)
	lastTermCode := fmt.Sprintf("max by (%s) (%s{})", byCtr, ksmLastTerminatedExitCode)
	lastTermCodeAligned := fmt.Sprintf("last_over_time((%s)[*2:*1])", lastTermCode)
	// Collapse last_terminated_reason into a single 0/1 series per container before last_over_time
	// so a previous crash's reason cannot leak into a subsequent crash with a different reason.
	// Encode 0.0001 when:
	//   - exitCode != 137 && lastTermIsOom == 1 -> childOomHint
	//   - exitCode == 137 && lastTermIsOom == 0 (e.g. SIGKILL Error) -> nonOom (do not suppress Pass 3 OOMs)
	// Where last_terminated_reason is absent (e.g. kubex-automation-stack allowlist), falls back to 0.
	lastTermIsOom := fmt.Sprintf(`last_over_time((max by (%s) (%s{reason="OOMKilled"} == 1) or max by (%s) (%s{} == 1) * 0)[*2:*1])`,
		byCtr, ksmLastTerminatedReason, byCtr, ksmLastTerminatedReason)
	lastTermReasonFlag := fmt.Sprintf("(((((%s == 1) and (%s != %d)) or ((%s == 0) and (%s == %d))) * 0 + %.4f) or (%s * 0))",
		lastTermIsOom, lastTermCodeAligned, oomKillExitCode,
		lastTermIsOom, lastTermCodeAligned, oomKillExitCode,
		auxiliaryFlagFraction, lastTermCodeAligned)
	podStart := fmt.Sprintf("max by (%s) (%s{} or %s{})", byPod, ksmPodStartTime, ksmPodCreated)
	tsDeltaPos := fmt.Sprintf("(idelta(%s) > 0)", lastTermTsGapSubq)
	tsFirst := fmt.Sprintf("(count_over_time(%s) == 1)", lastTermTsGapSubq)
	// Note: restarts_total increments when CrashLoopBackOff ends whereas last_terminated_timestamp
	// updates immediately on crash; across long scrape intervals (e.g. 120s), idelta(restarts_total)
	// can skew by +-1 if one scrape lands during backoff and the next lands after multiple attempts.
	restartsDelta := fmt.Sprintf("clamp_min(round(idelta(%s)), 1)", restartsGapSubq)
	countExpr := fmt.Sprintf("((%s and %s) or (%s * 0 + 1) or (clamp_min(%s, 1) and %s and on (%s) ((time() - %s) < %d)) or (%s and %s and ((time() - %s) <= %d)) or (%s and ((time() - %s) <= %d)))",
		restartsDelta, tsDeltaPos,
		tsDeltaPos,
		restartsAligned, tsFirst, byPod, podStart, newPodMaxAgeSeconds,
		restartsDelta, tsFirst, lastTermTsAligned, intervalSeconds,
		tsFirst, lastTermTsAligned, intervalSeconds)
	return fmt.Sprintf("((%s * %s) + ((%s / %d) + %s + %.1f))", countExpr, lastTermTsAligned, lastTermCodeAligned, exitCodeFactor, lastTermReasonFlag, fractionOffset)
}

func makeTerminatedEventQuery() string {
	const (
		byCtr       = "namespace,pod,uid,container"
		byCtrReason = "namespace,pod,uid,container,reason"
		byPod       = "namespace,pod,uid"
	)
	termByReason := fmt.Sprintf("max by (%s) ((%s{} == 1) or (%s{} == 1))", byCtrReason, ksmTerminatedReason, ksmTerminated)
	term := fmt.Sprintf("max by (%s) ((%s{} == 1) or (%s{} == 1))", byCtr, ksmTerminatedReason, ksmTerminated)
	oomReason := fmt.Sprintf(`max by (%s) (%s{reason="OOMKilled"} == 1)`, byCtr, ksmTerminatedReason)
	completedReason := fmt.Sprintf(`max by (%s) (%s{reason="Completed"} == 1)`, byCtr, ksmTerminatedReason)
	podSucceeded := fmt.Sprintf(`max by (%s) (%s{phase="Succeeded"} == 1)`, byPod, ksmPodStatusPhase)
	podFailed := fmt.Sprintf(`max by (%s) (%s{phase="Failed"} == 1)`, byPod, ksmPodStatusPhase)
	// Trigger on first appearance per termination reason within *15 scrapes while currently active
	// (preventing false replays after failed KSM scrapes while preserving Error->Completed), OR on
	// first appearance of a non-Completed container termination in a terminal Failed pod within *15
	// scrapes (catching same-reason restarts ending in terminal failure, e.g., Error->Running->Error
	// with phase="Failed", while preserving scrape-gap deduplication and skipping Completed siblings).
	termFailed := fmt.Sprintf("((%s unless %s) and on (%s) %s)", term, completedReason, byPod, podFailed)
	trig := fmt.Sprintf("(max by (%s) ((count_over_time((%s)[*%d:*1]) == 1) and %s) or ((count_over_time((%s)[*%d:*1]) == 1) and %s))",
		byCtr, termByReason, gapLookbackMultiplier, termByReason, termFailed, gapLookbackMultiplier, termFailed)
	// KSM exposes no numeric exit code for State.Terminated. When a child process is OOM-killed under
	// singleProcessOOMKill and PID 1 exits 0, pod phase="Succeeded" distinguishes it from a PID 1 OOM kill;
	// if PID 1 instead exits non-zero on a non-restarting pod, KSM reports reason="OOMKilled" with
	// phase="Failed", which is indistinguishable from a PID 1 137 OOM kill.
	oomSucceeded := fmt.Sprintf("((%s and on (%s) %s) * 0 + %.4f)", oomReason, byPod, podSucceeded, auxiliaryFlagFraction)
	oomCode := fmt.Sprintf("((%s * %d) / %d)", oomReason, oomKillExitCode, exitCodeFactor)
	completedCode := fmt.Sprintf("((%s * 0) / %d)", completedReason, exitCodeFactor)
	fallbackCode := fmt.Sprintf("(%s / %d)", term, exitCodeFactor)
	mappedExitCode := fmt.Sprintf("(%s or %s or %s or %s)", oomSucceeded, oomCode, completedCode, fallbackCode)
	// For non-zero exits (>= 0.001), set 0.0001 when pod phase="Failed" so terminal pod failures
	// are not suppressed as transient pre-restart samples (which occur while pod phase="Running").
	failedTerminalHint := fmt.Sprintf("(((%s >= %.3f) and on (%s) %s) * 0 + %.4f or (%s * 0))",
		mappedExitCode, minNonZeroExitFraction, byPod, podFailed, auxiliaryFlagFraction, term)
	firstSucceeded := fmt.Sprintf("count_over_time((%s)[*%d:*1]) == 1", podSucceeded, gapLookbackMultiplier)
	reconcile := fmt.Sprintf("((%s and on (%s) (%s)) + %.1f)", oomSucceeded, byPod, firstSucceeded, oomReconciliationMarker+fractionOffset)
	return fmt.Sprintf("((%s + (%s + %s + %.1f)) or %s)", trig, mappedExitCode, failedTerminalHint, fractionOffset, reconcile)
}

func makeSingleProcessOomEventQuery(groupClause string) string {
	const (
		cgroupFilter = `container!="",container!="POD",name!~"k8s_POD_.*"`
		byCgroup     = "namespace,pod,container,id,name"
		byOwnerCtr   = "namespace,pod,container,owner_kind,owner_name,job,replicaset,replicationcontroller"
	)
	oom := fmt.Sprintf(`max by (%s) (%s{%s})`, byCgroup, cadvisorOomKillsMetric, cgroupFilter)
	oomSubq := fmt.Sprintf("(%s)[*2:*1]", oom)
	oomGapSubq := fmt.Sprintf("(%s)[*%d:*1]", oom, gapLookbackMultiplier)
	podStart := fmt.Sprintf("max by (namespace,pod) (%s{} or %s{})", ksmPodStartTime, ksmPodCreated)
	// When a container restarts in a pod older than 5m, kubelet creates a new cgroup series and updates
	// kube_pod_container_status_last_terminated_timestamp (present in both kubex-automation-stack and OpenShift).
	// Allow 600s (restartedCtrMaxAgeSeconds) so a container resuming after kubelet's 5m max CrashLoopBackOff is covered.
	lastRestart := fmt.Sprintf("max by (namespace,pod,container) (%s{})", ksmLastTerminatedTimestamp)
	// Match the newest grid point. The cAdvisor selector sets the grid's interval even without a sample.
	// Prometheus 2.x also includes the preceding point at the range boundary.
	gridTime := fmt.Sprintf("max_over_time((absent(%s{%s}) * 0 + time() or vector(time()))[*1:*1])", cadvisorOomKillsMetric, cgroupFilter)
	oomPresent := fmt.Sprintf("(last_over_time((%s * 0 + time())[*1:*1]) == on () group_left %s)", oom, gridTime)
	firstOom := fmt.Sprintf("((last_over_time(%s) > 0) and (count_over_time(%s) == 1) and %s)", oomSubq, oomGapSubq, oomPresent)
	pending := fmt.Sprintf("max_over_time((%s)[%s:*1])", firstOom, firstOomLookback)
	// Keep the first positive count until KSM metadata and ownership can both match it.
	ready := fmt.Sprintf("(((%s and on (namespace,pod) ((time() - %s) < %d)) or (%s and on (namespace,pod,container) ((time() - %s) < %d)))%s)",
		pending, podStart, newPodMaxAgeSeconds, pending, lastRestart, restartedCtrMaxAgeSeconds, groupClause)
	readyByCgroup := fmt.Sprintf("max by (%s) (%s)", byCgroup, ready)
	firstReady := fmt.Sprintf("(%s and on (%s) (count_over_time((%s)[%s:*1]) == 1))", ready, byCgroup, readyByCgroup, firstOomLookback)
	increase := fmt.Sprintf("(((round(idelta(%s)) > 0) and %s)%s)", oomGapSubq, oomPresent, groupClause)
	// A later increment can be ready in the same step as the retained first count.
	oomCount := fmt.Sprintf(`clamp_max(sum by (%s) (%s or label_replace(%s, "oom_first", "true", "container", ".+")), %d)`,
		byOwnerCtr, increase, firstReady, maxEventCount)
	return fmt.Sprintf("(%s + (%.4f + %.1f))", oomCount, hiddenOomKillFraction, fractionOffset)
}

func warnMissingLastTerminatedTimestampQuery(interval time.Duration) string {
	restarts := common.AggOverTimeQuerySubQueries(ksmRestartsTotal+common.Braces, common.Max, interval, common.UnknownValue)
	lastTermTs := common.AggOverTimeQuerySubQueries(ksmLastTerminatedTimestamp+common.Braces, common.Present, interval, common.UnknownValue)
	return fmt.Sprintf("(max(%s) > 0) unless max(%s)", restarts, lastTermTs)
}

func warnMissingLastTerminatedTimestamp() {
	query := warnMissingLastTerminatedTimestampQuery(common.Interval)
	results, _, err := common.CollectMetric(2, query, common.TimeRangeEndTimeOnly())
	for cluster, result := range results {
		if result == nil || common.IsNoDataError(result.Error) {
			delete(results, cluster)
		}
	}
	common.ProcessResults(1, results, err, query, func(cluster string, result model.Matrix) {
		if result.Len() > 0 {
			common.LogCluster(1, common.Warn, common.ClusterFormat+" metric %s is absent while %s > 0; container restart exit events require kube-state-metrics >= v2.12.0 with %s enabled",
				cluster, true, cluster, ksmLastTerminatedTimestamp, ksmRestartsTotal, ksmLastTerminatedTimestamp)
		}
	})
}

func Events() {
	warnMissingLastTerminatedTimestamp()
	common.RegisterClusterQueryExclusion(noSingleProcessOomKills, excludeSingleProcessOomKills)
	defer common.UnregisterClusterQueryExclusion(noSingleProcessOomKills)
	passes := buildEventQueryPasses(common.Interval)
	groupClauses := buildGroupClauses(common.Event)
	getEvents(passes, groupClauses)
}

type containerIncarnationKey struct {
	ns, pod, uid, container string
}

type podContainerKey struct {
	ns, pod, container string
}

type dedupStepKey struct {
	ns, pod, uid, container string
	ts                      model.Time
}

type recordedEvent struct {
	fields string
	ev     decodedExitEvent
}

type pass1ExitRecord struct {
	ev           decodedExitEvent
	childOomHint bool
}

type pass2ExitRecord struct {
	eventIndex int
	exitIndex  int
	terminal   bool
}

type containerExitRecord struct {
	ev     decodedExitEvent
	pass   eventPassKind
	nonOom bool
}

type childOomHintRecord struct {
	pcKey    podContainerKey
	fields   string
	exitTime model.Time
}

type clusterEventAccumulator struct {
	ksmSi, cadvisorSi time.Duration
	pass1ByInc        map[containerIncarnationKey][]pass1ExitRecord
	pass2ByInc        map[containerIncarnationKey]pass2ExitRecord
	exitsByPodCtr     map[podContainerKey][]containerExitRecord
	pass3ByPodCtr     map[podContainerKey][]decodedExitEvent
	childOomHints     []childOomHintRecord
	seenInPass        [numEventPasses]map[dedupStepKey]bool
	events            []recordedEvent
}

func newClusterEventAccumulator(ksmSi, cadvisorSi time.Duration) *clusterEventAccumulator {
	acc := &clusterEventAccumulator{
		ksmSi:         ksmSi,
		cadvisorSi:    cadvisorSi,
		pass1ByInc:    make(map[containerIncarnationKey][]pass1ExitRecord),
		pass2ByInc:    make(map[containerIncarnationKey]pass2ExitRecord),
		exitsByPodCtr: make(map[podContainerKey][]containerExitRecord),
		pass3ByPodCtr: make(map[podContainerKey][]decodedExitEvent),
	}
	for i := range acc.seenInPass {
		acc.seenInPass[i] = make(map[dedupStepKey]bool)
	}
	return acc
}

func (acc *clusterEventAccumulator) addMatrix(cluster string, pass eventPassKind, result model.Matrix, processor *common.QueryProcessor, peep *ProcessExitEventProvider) {
	if processor == nil || result.Len() == 0 {
		return
	}
	fp := &common.FieldProvider{Cluster: cluster, MetricFields: processor.MetricFields, ConvF: processor.FF}
	for _, ss := range result {
		if len(ss.Values) == 0 {
			continue
		}
		fields, ok := fp.Fields(ss.Metric)
		if !ok {
			continue
		}
		ns := common.GetValue(ss, common.Namespace)
		pod := common.GetValue(ss, common.Pod)
		uid := common.GetValue(ss, uidLabel)
		ctr := common.GetValue(ss, common.Container)
		incKey := containerIncarnationKey{ns: ns, pod: pod, uid: uid, container: ctr}
		pcKey := podContainerKey{ns: ns, pod: pod, container: ctr}
		for i := range ss.Values {
			ev, valid := peep.decode(&ss.Values[i])
			if !valid {
				continue
			}
			stepKey := dedupStepKey{ns: ns, pod: pod, uid: uid, container: ctr, ts: ev.time}
			if acc.seenInPass[pass][stepKey] {
				continue
			}
			switch pass {
			case passLastTerminated:
				// Pass 1 always represents a PID 1 container exit; the 0.0001 flag (!ev.isPid1)
				// encodes childOomHint when exitCode != 137, or nonOom (explicit non-OOMKilled reason)
				// when exitCode == 137.
				auxFlag := !ev.isPid1
				childOomHint := ev.exitCode != oomKillExitCode && auxFlag
				nonOom := ev.exitCode == oomKillExitCode && auxFlag
				ev.isPid1 = true
				acc.seenInPass[pass][stepKey] = true
				acc.pass1ByInc[incKey] = append(acc.pass1ByInc[incKey], pass1ExitRecord{ev: ev, childOomHint: childOomHint})
				acc.exitsByPodCtr[pcKey] = append(acc.exitsByPodCtr[pcKey], containerExitRecord{ev: ev, pass: pass, nonOom: nonOom})
				acc.events = append(acc.events, recordedEvent{fields: fields, ev: ev})
				if childOomHint {
					acc.childOomHints = append(acc.childOomHints, childOomHintRecord{pcKey: pcKey, fields: fields, exitTime: ev.time})
				}
			case passStateTerminated:
				// Pass 2 always represents a PID 1 container exit; the 0.0001 flag (!ev.isPid1)
				// encodes childOomHint when exitCode == 0 (reason="OOMKilled" + phase="Succeeded"),
				// or terminalFailure when exitCode != 0 (pod phase="Failed").
				auxFlag := !ev.isPid1
				childOomHint := ev.exitCode == 0 && auxFlag
				terminalFailure := ev.exitCode != 0 && auxFlag
				ev.isPid1 = true
				if ev.count == oomReconciliationMarker {
					if acc.reconcilePass2Oom(incKey, pcKey, ev.time) {
						acc.seenInPass[pass][stepKey] = true
					}
					continue
				}
				if !terminalFailure && acc.isTransientPreRestartDuplicate(incKey, ev) {
					continue
				}
				if acc.isDuplicatePass2Termination(incKey, ev) {
					continue
				}
				acc.seenInPass[pass][stepKey] = true
				acc.pass2ByInc[incKey] = pass2ExitRecord{
					eventIndex: len(acc.events),
					exitIndex:  len(acc.exitsByPodCtr[pcKey]),
					terminal:   childOomHint || terminalFailure,
				}
				acc.exitsByPodCtr[pcKey] = append(acc.exitsByPodCtr[pcKey], containerExitRecord{ev: ev, pass: pass})
				acc.events = append(acc.events, recordedEvent{fields: fields, ev: ev})
				if childOomHint {
					acc.childOomHints = append(acc.childOomHints, childOomHintRecord{pcKey: pcKey, fields: fields, exitTime: ev.time})
				}
			case passSingleProcessOom:
				if acc.isContainerExitOomDuplicate(pcKey, ev) {
					continue
				}
				acc.seenInPass[pass][stepKey] = true
				acc.pass3ByPodCtr[pcKey] = append(acc.pass3ByPodCtr[pcKey], ev)
				acc.events = append(acc.events, recordedEvent{fields: fields, ev: ev})
			}
		}
	}
}

func (acc *clusterEventAccumulator) reconcilePass2Oom(incKey containerIncarnationKey, pcKey podContainerKey, succeededAt model.Time) bool {
	// A correction can replace an observation from this collection only.
	prev, ok := acc.pass2ByInc[incKey]
	if !ok || prev.terminal {
		return false
	}
	event := &acc.events[prev.eventIndex]
	if event.ev.exitCode != oomKillExitCode || event.ev.time >= succeededAt {
		return false
	}
	for _, p1 := range acc.pass1ByInc[incKey] {
		if p1.ev.time.Time().After(event.ev.time.Time().Add(exactExitClockSkew)) && p1.ev.time <= succeededAt {
			return false
		}
	}
	// Correct the first observation before Pass 3 checks nearby PID 1 exits.
	event.ev.exitCode = 0
	acc.exitsByPodCtr[pcKey][prev.exitIndex].ev = event.ev
	prev.terminal = true
	acc.pass2ByInc[incKey] = prev
	acc.childOomHints = append(acc.childOomHints, childOomHintRecord{pcKey: pcKey, fields: event.fields, exitTime: event.ev.time})
	return true
}

func (acc *clusterEventAccumulator) isTransientPreRestartDuplicate(incKey containerIncarnationKey, ev decodedExitEvent) bool {
	for _, p1 := range acc.pass1ByInc[incKey] {
		dt := ev.time.Time().Sub(p1.ev.time.Time())
		if dt >= -acc.ksmSi && dt <= 2*acc.ksmSi &&
			((ev.exitCode == 0) == (p1.ev.exitCode == 0) || (p1.childOomHint && ev.exitCode == oomKillExitCode)) {
			return true
		}
	}
	return false
}

func (acc *clusterEventAccumulator) isDuplicatePass2Termination(incKey containerIncarnationKey, ev decodedExitEvent) bool {
	prev, ok := acc.pass2ByInc[incKey]
	if !ok {
		return false
	}
	if prev.terminal {
		return true
	}
	// If this container incarnation already emitted a Pass 2 termination with the same exit code
	// (e.g., a Completed Job reappearing after a >15-scrape KSM outage, or a finished container in a
	// multi-container pod whose phase later flips Running -> Failed) and no Pass 1 restart occurred
	// after the prior observation, suppress the replay.
	prevEvent := acc.events[prev.eventIndex].ev
	if ev.exitCode != prevEvent.exitCode {
		return false
	}
	for _, p1 := range acc.pass1ByInc[incKey] {
		if p1.ev.time.Time().After(prevEvent.time.Time().Add(exactExitClockSkew)) {
			return false
		}
	}
	return true
}

func (acc *clusterEventAccumulator) isContainerExitOomDuplicate(pcKey podContainerKey, ev decodedExitEvent) bool {
	maxSi := max(acc.ksmSi, acc.cadvisorSi)
	for _, exitRec := range acc.exitsByPodCtr[pcKey] {
		if exitRec.ev.exitCode != oomKillExitCode || exitRec.nonOom {
			continue
		}
		lowerBound := -2 * acc.ksmSi
		upperBound := 2 * maxSi
		if exitRec.pass == passLastTerminated {
			lowerBound = -exactExitClockSkew
			upperBound = 2 * acc.cadvisorSi
		}
		dt := ev.time.Time().Sub(exitRec.ev.time.Time())
		if dt >= lowerBound && dt <= upperBound {
			return true
		}
	}
	return false
}

func (acc *clusterEventAccumulator) hasCoveringPass3Oom(pcKey podContainerKey, exitTime model.Time) bool {
	var prevExitTime model.Time
	for _, exitRec := range acc.exitsByPodCtr[pcKey] {
		if exitRec.ev.time < exitTime && exitRec.ev.time > prevExitTime {
			prevExitTime = exitRec.ev.time
		}
	}
	maxSi := max(acc.ksmSi, acc.cadvisorSi)
	upperBound := exitTime.Time().Add(2 * maxSi)
	for _, p3 := range acc.pass3ByPodCtr[pcKey] {
		if prevExitTime > 0 && p3.time <= prevExitTime {
			continue
		}
		if !p3.time.Time().After(upperBound) {
			return true
		}
	}
	return false
}

func (acc *clusterEventAccumulator) finalEvents() []recordedEvent {
	out := make([]recordedEvent, len(acc.events), len(acc.events)+len(acc.childOomHints))
	copy(out, acc.events)
	for _, hint := range acc.childOomHints {
		if acc.hasCoveringPass3Oom(hint.pcKey, hint.exitTime) {
			continue
		}
		out = append(out, recordedEvent{
			fields: hint.fields,
			ev: decodedExitEvent{
				time:     hint.exitTime,
				exitCode: oomKillExitCode,
				isPid1:   false,
				count:    1,
			},
		})
	}
	return out
}

type sortableRecordedEvent struct {
	cleanFields string
	splitFields []string
	ev          decodedExitEvent
}

func compareSortableEvents(a, b sortableRecordedEvent) int {
	for i := 0; i < len(a.splitFields) && i < len(b.splitFields); i++ {
		if a.splitFields[i] != b.splitFields[i] {
			return strings.Compare(a.splitFields[i], b.splitFields[i])
		}
	}
	if len(a.splitFields) != len(b.splitFields) {
		return len(a.splitFields) - len(b.splitFields)
	}
	if a.ev.time != b.ev.time {
		if a.ev.time < b.ev.time {
			return -1
		}
		return 1
	}
	if a.ev.isPid1 != b.ev.isPid1 {
		if !a.ev.isPid1 {
			return -1
		}
		return 1
	}
	if a.ev.exitCode != b.ev.exitCode {
		return a.ev.exitCode - b.ev.exitCode
	}
	return 0
}

func writeRecordedEvents(file io.Writer, clusterName string, events []recordedEvent) error {
	sorted := make([]sortableRecordedEvent, len(events))
	for i, rec := range events {
		clean := common.ReplaceSemiColons(rec.fields)
		sorted[i] = sortableRecordedEvent{
			cleanFields: clean,
			splitFields: strings.Split(clean, common.Comma),
			ev:          rec.ev,
		}
	}
	sort.SliceStable(sorted, func(i, j int) bool {
		return compareSortableEvents(sorted[i], sorted[j]) < 0
	})
	for _, rec := range sorted {
		ts := common.FormatTime(rec.ev.time)
		for i := 0; i < rec.ev.count; i++ {
			if _, err := fmt.Fprintf(file, "%s,", clusterName); err != nil {
				return err
			}
			if rec.cleanFields != common.Empty {
				if _, err := fmt.Fprintf(file, "%s,", rec.cleanFields); err != nil {
					return err
				}
			}
			if _, err := fmt.Fprintf(file, "%s,%d,%v\n", ts, rec.ev.exitCode, rec.ev.isPid1); err != nil {
				return err
			}
		}
	}
	return nil
}

func getEvents(passes []eventQueryPass, groupClauses map[string]*queryProcessorBuilder) {
	csvHeaderFormat, f := common.GetCsvHeaderFormat(common.ContainerEntityKind, common.Event)
	if !f {
		common.LogError(fmt.Errorf("no CSV header format found"), common.EntityFormat, common.ContainerEntityKind)
		return
	}
	peep := &ProcessExitEventProvider{}
	rng := peep.CalculateRange()

	clauses := make([]string, 0, len(groupClauses))
	for groupClause := range groupClauses {
		clauses = append(clauses, groupClause)
	}
	sort.Strings(clauses)

	accumulators := make(map[string]*clusterEventAccumulator)
	getAcc := func(cluster string) *clusterEventAccumulator {
		acc, ok := accumulators[cluster]
		if !ok {
			acc = newClusterEventAccumulator(
				common.GetScrapeInterval(cluster, ksmLastTerminatedTimestamp),
				common.GetScrapeInterval(cluster, cadvisorOomKillsMetric),
			)
			accumulators[cluster] = acc
		}
		return acc
	}

	for _, pass := range passes {
		for _, groupClause := range clauses {
			processor := groupClauses[groupClause].getQueryProcessor()
			query := pass.query(groupClause)
			results, _, err := common.CollectMetric(2, query, rng)
			for cluster, result := range results {
				if result == nil || common.IsNoDataError(result.Error) {
					delete(results, cluster)
				}
			}
			common.ProcessResultsWithMetric(1, eventMetricName, results, err, query, func(cluster string, result model.Matrix) {
				if result.Len() == 0 {
					return
				}
				getAcc(cluster).addMatrix(cluster, pass.kind, result, processor, peep)
			})
		}
	}

	for cluster, acc := range accumulators {
		events := acc.finalEvents()
		if len(events) == 0 {
			continue
		}
		file := common.InitWorkloadFile(cluster, common.Events, common.ContainerEntityKind, csvHeaderFormat, eventMetricName)
		if file == nil {
			continue
		}
		if err := writeRecordedEvents(file, cluster, events); err != nil {
			common.LogError(err, common.ClusterFileFormat, cluster, common.Events)
		}
		if err := file.Close(); err != nil {
			common.LogError(err, common.ClusterFileFormat, cluster, common.Events)
		}
	}
}
