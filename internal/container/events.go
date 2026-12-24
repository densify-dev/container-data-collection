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
	childOomHintFraction              = 0.0001
	hiddenOomKillFraction             = 0.1371
	oomKillExitCode                   = 137
	majorSingleProcessOomKill  uint64 = 1
	minorSingleProcessOomKill  uint64 = 32
	exitCodeFactor                    = 1000
	isPid1Factor                      = 10000
	residualFactor                    = isPid1Factor / exitCodeFactor
	fractionOffset                    = 0.5
	maxEventCount                     = 100 // should probably be a single digit, take 100 to be on the safe side
	newPodMaxAgeSeconds        int64  = 300
	staleEventGrace                   = 5 * time.Minute
	scrapeClockSkewGrace              = time.Minute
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

// TimeAndValues unpacks a Prometheus SamplePair (Timestamp and Value) into an event timestamp,
// exit code, isPid1 flag, and event count.
//
// As the value is a single float64, it is constructed as follows:
//  1. The integer part of the value is either the event count (<= maxEventCount, using the
//     Prometheus evaluation timestamp), or the exact Unix termination timestamp multiplied by
//     the event count.
//  2. The fractional part of the value is constructed as follows:
//     a) Exit code (0..255) divided by 1,000
//     b) Numeric value of !isPid1 divided by 10,000 (true -> 0, false -> 0.0001)
//     c) Offset 0.5 so math.Modf() does not underflow the integer part due to float precision
//     d) Sum in the range 0.5000..0.7551
func (peep *ProcessExitEventProvider) TimeAndValues(value *model.SamplePair) *common.TimeAndValues {
	ev, ok := peep.decode(value)
	if !ok {
		return nil
	}
	return &common.TimeAndValues{
		Time:   ev.time,
		Values: fmt.Sprintf("%d,%v", ev.exitCode, ev.isPid1),
		Count:  ev.count,
	}
}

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

func buildEventQueryPasses(interval time.Duration) []eventQueryPass {
	intervalSeconds := max(int64(interval.Seconds()), newPodMaxAgeSeconds)
	return []eventQueryPass{
		{kind: passLastTerminated, baseQuery: makeRestartEventQuery(intervalSeconds)},
		{kind: passStateTerminated, baseQuery: makeTerminatedEventQuery()},
		// In Kubernetes >= 1.32, kubelet supports singleProcessOOMKill: true on cgroups v2
		// (https://github.com/kubernetes/kubernetes/pull/126096), allowing child-process OOM kills
		// where PID 1 stays alive without triggering a KSM container exit or restart.
		{kind: passSingleProcessOom, baseQuery: makeSingleProcessOomEventQuery()},
	}
}

func makeRestartEventQuery(intervalSeconds int64) string {
	if intervalSeconds < newPodMaxAgeSeconds {
		intervalSeconds = newPodMaxAgeSeconds
	}
	const (
		byCtr = "namespace,pod,uid,container"
		byPod = "namespace,pod,uid"
	)
	lastTermTs := fmt.Sprintf("max by (%s) (%s{})", byCtr, ksmLastTerminatedTimestamp)
	lastTermTsSubq := fmt.Sprintf("(%s)[*2:*1]", lastTermTs)
	lastTermTsAligned := fmt.Sprintf("last_over_time(%s)", lastTermTsSubq)
	restarts := fmt.Sprintf("max by (%s) (%s{})", byCtr, ksmRestartsTotal)
	restartsSubq := fmt.Sprintf("(%s)[*2:*1]", restarts)
	restartsAligned := fmt.Sprintf("last_over_time(%s)", restartsSubq)
	lastTermCode := fmt.Sprintf("max by (%s) (%s{})", byCtr, ksmLastTerminatedExitCode)
	lastTermCodeAligned := fmt.Sprintf("last_over_time((%s)[*2:*1])", lastTermCode)
	lastTermOomReason := fmt.Sprintf(`max by (%s) (%s{reason="OOMKilled"})`, byCtr, ksmLastTerminatedReason)
	lastTermChildOom := fmt.Sprintf("(((last_over_time((%s)[*2:*1]) == 1) and (%s != %d)) * %.4f or (%s * 0))",
		lastTermOomReason, lastTermCodeAligned, oomKillExitCode, childOomHintFraction, lastTermCodeAligned)
	podStart := fmt.Sprintf("max by (%s) (%s{} or %s{})", byPod, ksmPodStartTime, ksmPodCreated)
	tsDeltaPos := fmt.Sprintf("(idelta(%s) > 0)", lastTermTsSubq)
	tsFirst := fmt.Sprintf("(count_over_time(%s) == 1)", lastTermTsSubq)
	restartsDelta := fmt.Sprintf("clamp_min(round(idelta(%s)), 1)", restartsSubq)
	countExpr := fmt.Sprintf("((%s and %s) or (%s * 0 + 1) or (clamp_min(%s, 1) and %s and on (%s) ((time() - %s) < %d)) or (%s and ((time() - %s) <= %d)))",
		restartsDelta, tsDeltaPos,
		tsDeltaPos,
		restartsAligned, tsFirst, byPod, podStart, newPodMaxAgeSeconds,
		tsFirst, lastTermTsAligned, intervalSeconds)
	return fmt.Sprintf("((%s * %s) + (%s / %d) + %s + %.1f)", countExpr, lastTermTsAligned, lastTermCodeAligned, exitCodeFactor, lastTermChildOom, fractionOffset)
}

func makeTerminatedEventQuery() string {
	const (
		byCtr = "namespace,pod,uid,container"
		byPod = "namespace,pod,uid"
	)
	term := fmt.Sprintf("max by (%s) ((%s{} == 1) or (%s{} == 1))", byCtr, ksmTerminatedReason, ksmTerminated)
	trig := fmt.Sprintf("(count_over_time((%s)[*2:*1]) == 1)", term)
	oomReason := fmt.Sprintf(`max by (%s) (%s{reason="OOMKilled"} == 1)`, byCtr, ksmTerminatedReason)
	podSucceeded := fmt.Sprintf(`max by (%s) (%s{phase="Succeeded"} == 1)`, byPod, ksmPodStatusPhase)
	oomSucceeded := fmt.Sprintf("((%s and on (%s) %s) * 0 + %.4f)", oomReason, byPod, podSucceeded, childOomHintFraction)
	oomCode := fmt.Sprintf("((%s * %d) / %d)", oomReason, oomKillExitCode, exitCodeFactor)
	completedCode := fmt.Sprintf(`((max by (%s) (%s{reason="Completed"} == 1) * 0) / %d)`, byCtr, ksmTerminatedReason, exitCodeFactor)
	fallbackCode := fmt.Sprintf("(%s / %d)", term, exitCodeFactor)
	mappedExitCode := fmt.Sprintf("(%s or %s or %s or %s)", oomSucceeded, oomCode, completedCode, fallbackCode)
	return fmt.Sprintf("(%s + %s + %.1f)", trig, mappedExitCode, fractionOffset)
}

func makeSingleProcessOomEventQuery() string {
	oom := fmt.Sprintf(`max by (namespace,pod,container,id,name) (%s{container!="",container!="POD",name!~"k8s_POD_.*"})`, cadvisorOomKillsMetric)
	oomSubq := fmt.Sprintf("(%s)[*2:*1]", oom)
	podStart := fmt.Sprintf("max by (namespace,pod) (%s{} or %s{})", ksmPodStartTime, ksmPodCreated)
	oomCount := fmt.Sprintf("sum by (namespace,pod,container) ((round(idelta(%s)) > 0) or ((last_over_time(%s) > 0) and (count_over_time(%s) == 1) and on (namespace,pod) ((time() - %s) < %d)))",
		oomSubq, oomSubq, oomSubq, podStart, newPodMaxAgeSeconds)
	return fmt.Sprintf("(%s + %.4f + %.1f)", oomCount, hiddenOomKillFraction, fractionOffset)
}

func Events() {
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

type childOomHintRecord struct {
	pcKey    podContainerKey
	fields   string
	exitTime model.Time
}

type clusterEventAccumulator struct {
	ksmSi, cadvisorSi time.Duration
	pass1ByInc        map[containerIncarnationKey][]pass1ExitRecord
	exitsByPodCtr     map[podContainerKey][]decodedExitEvent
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
		exitsByPodCtr: make(map[podContainerKey][]decodedExitEvent),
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
	fp := &common.FieldProvider{Cluster: cluster, MetricFields: processor.MetricFields, ConvF: processor.FF, QProv: peep}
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
				// indicates last_terminated_reason="OOMKilled" with exitCode != 137 (child OOM).
				childOomHint := !ev.isPid1
				ev.isPid1 = true
				acc.seenInPass[pass][stepKey] = true
				acc.pass1ByInc[incKey] = append(acc.pass1ByInc[incKey], pass1ExitRecord{ev: ev, childOomHint: childOomHint})
				acc.exitsByPodCtr[pcKey] = append(acc.exitsByPodCtr[pcKey], ev)
				acc.events = append(acc.events, recordedEvent{fields: fields, ev: ev})
				if childOomHint {
					acc.childOomHints = append(acc.childOomHints, childOomHintRecord{pcKey: pcKey, fields: fields, exitTime: ev.time})
				}
			case passStateTerminated:
				// Pass 2 always represents a PID 1 container exit; the 0.0001 flag (!ev.isPid1)
				// indicates terminated_reason="OOMKilled" with pod phase="Succeeded" (exitCode 0 + child OOM).
				childOomHint := !ev.isPid1
				ev.isPid1 = true
				if acc.isTransientPreRestartDuplicate(incKey, ev) {
					continue
				}
				acc.seenInPass[pass][stepKey] = true
				acc.exitsByPodCtr[pcKey] = append(acc.exitsByPodCtr[pcKey], ev)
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

func (acc *clusterEventAccumulator) isContainerExitOomDuplicate(pcKey podContainerKey, ev decodedExitEvent) bool {
	maxSi := max(acc.ksmSi, acc.cadvisorSi)
	for _, exitEv := range acc.exitsByPodCtr[pcKey] {
		if exitEv.exitCode != oomKillExitCode {
			continue
		}
		dt := ev.time.Time().Sub(exitEv.time.Time())
		if dt >= -2*maxSi && dt <= 2*maxSi {
			return true
		}
	}
	return false
}

func (acc *clusterEventAccumulator) hasCoveringPass3Oom(pcKey podContainerKey, exitTime model.Time) bool {
	var prevExitTime model.Time
	for _, exitEv := range acc.exitsByPodCtr[pcKey] {
		if exitEv.time < exitTime && exitEv.time > prevExitTime {
			prevExitTime = exitEv.time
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

func compareRecordedEvents(a, b recordedEvent) int {
	af := strings.Split(common.ReplaceSemiColons(a.fields), common.Comma)
	bf := strings.Split(common.ReplaceSemiColons(b.fields), common.Comma)
	for i := 0; i < len(af) && i < len(bf); i++ {
		if af[i] != bf[i] {
			return strings.Compare(af[i], bf[i])
		}
	}
	if len(af) != len(bf) {
		return len(af) - len(bf)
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
	sorted := make([]recordedEvent, len(events))
	copy(sorted, events)
	sort.SliceStable(sorted, func(i, j int) bool {
		return compareRecordedEvents(sorted[i], sorted[j]) < 0
	})
	for _, rec := range sorted {
		fields := common.ReplaceSemiColons(rec.fields)
		ts := common.FormatTime(rec.ev.time)
		for i := 0; i < rec.ev.count; i++ {
			if _, err := fmt.Fprintf(file, "%s,", clusterName); err != nil {
				return err
			}
			if fields != common.Empty {
				if _, err := fmt.Fprintf(file, "%s,", fields); err != nil {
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
			query := pass.baseQuery + groupClause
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
