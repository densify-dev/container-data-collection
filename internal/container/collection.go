package container

import (
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/densify-dev/container-data-collection/internal/common"
	"github.com/densify-dev/container-data-collection/internal/node"
	"github.com/prometheus/common/model"
)

const (
	nsIdx = iota
	podIdx
	containerIdx
)

func containerLabelValues(ss *model.SampleStream) (string, string, string, bool) {
	vals, ok := common.GetLabelsValues(ss, []string{common.Namespace, common.Pod, common.Container})
	return vals[common.Namespace], vals[common.Pod], vals[common.Container], ok
}

type labelNamesType int

type queryProcessorBuilder struct {
	lnt labelNamesType
	th  *typeHolder
}

const (
	podLabelNames labelNamesType = iota
	fullOwnerLabelNames
	typeOwnerLabelNames
)

func (qpb *queryProcessorBuilder) getQueryProcessor() (qp *common.QueryProcessor) {
	if qpb == nil {
		return
	}
	var nms []model.LabelName
	switch qpb.lnt {
	case podLabelNames:
		nms = stdPodLabels
	case fullOwnerLabelNames:
		nms = fullOwnerLabels
	case typeOwnerLabelNames:
		nms = typeOwnerLabels
	default:
		return
	}
	names := append(nms, model.LabelName(common.Container))
	var ff common.FieldsFunc
	if qpb.th != nil {
		ff = qpb.th.containerFields
	}
	qp = &common.QueryProcessor{
		MetricFields: names,
		FF:           ff,
	}
	return
}

var stdPodLabels = []model.LabelName{common.Namespace, common.Pod}
var typeOwnerLabels = []model.LabelName{common.Namespace, model.LabelName(ownerName)}
var fullOwnerLabels = append(typeOwnerLabels, model.LabelName(ownerKind))

type metricHolder struct {
	gpuExporter  string
	metric       string
	isOTelMetric bool
}

var metricRequireSameObject = map[string]bool{createTime: true, common.CurrentSizeName: true}

func getOwnerId(cluster, nsName string, objId *objectId) (ownerId *objectId, ok bool) {
	if objId != nil {
		var o *ownership
		if o, ok = ownerships[cluster][objId.Key(nsName)]; ok {
			ownerId = o.getTopLevelOwner()
		} else {
			ownerId, ok = objId, true
		}
	}
	return
}

func getOwner(cluster, nsName string, ns *namespace, objId *objectId) (obj *k8sObject, ok bool) {
	if ns != nil {
		var ownerId *objectId
		if ownerId, ok = getOwnerId(cluster, nsName, objId); ok {
			obj, ok = ns.objects[ownerId.Key(nsName)]
		}
	}
	return
}

func getContainer(cluster string, ss *model.SampleStream) (c *container, cwp *containerWorkloadProducer, ok bool) {
	nsName, podName, containerName, ok := containerLabelValues(ss)
	if ok {
		var ns *namespace
		if ns, ok = namespaces[cluster][nsName]; ok {
			podId := &objectId{kind: common.Pod, name: podName}
			var owner *k8sObject
			if owner, ok = getOwner(cluster, nsName, ns, podId); ok {
				if c, ok = owner.containers[containerName]; ok {
					cwp = &containerWorkloadProducer{cluster: cluster, nsName: nsName, obj: owner, c: c}
				}
			}
		}
	}
	return
}

func getOTelContainer(cluster string, ss *model.SampleStream) (c *container, ok bool) {
	var vals map[string]string
	if vals, ok = common.GetLabelsValues(ss, []string{common.SemconvNamespaceName, common.SemconvKind, common.SemconvOwnerName, common.SemconvContainerName}); ok {
		var ns *namespace
		nsName := vals[common.SemconvNamespaceName]
		if ns, ok = namespaces[cluster][nsName]; ok {
			var obj *k8sObject
			objId := &objectId{kind: vals[common.SemconvKind], name: vals[common.SemconvOwnerName]}
			if obj, ok = ns.objects[strings.ToLower(objId.Key(nsName))]; ok {
				c, ok = obj.containers[vals[common.SemconvContainerName]]
			}
		}
	}
	return
}

func (mh *metricHolder) getContainerMetric(cluster string, result model.Matrix) {
	for _, ss := range result {
		var c *container
		var cwp *containerWorkloadProducer
		var ok bool
		if mh.isOTelMetric {
			c, ok = getOTelContainer(cluster, ss)
		} else {
			c, cwp, ok = getContainer(cluster, ss)
		}
		if !ok {
			continue
		}
		value := common.LastValue(ss)
		resource, _ := common.GetLabelValue(ss, common.Resource)
		switch mh.metric {
		case common.Limits:
			switch resource {
			case common.Memory:
				if cwp.collectResource(common.MemoryLimits, ss, common.MiB[float64]) {
					c.memLimit = common.IntMiB(value)
				}
			case common.Cpu:
				if cwp.collectResource(common.CpuLimits, ss, common.MCores[float64]) {
					c.cpuLimit = common.IntMCores(value)
				}
			case common.NvidiaGpuResource:
				if common.GetGpuExporterType(range5Min, cluster) == common.Dcgm && cwp.collectResource(common.GpuLimits, ss, nil) {
					c.gpuLimit = int(value)
					c.gpuLimitFloat = value
				}
			case common.EphemeralStorage:
				if cwp.collectResource(common.EphemeralStorageLimits, ss, nil) {
					c.ephemeralStorageLimit = common.IntMiB(value)
				}
			}
		case common.Requests:
			switch resource {
			case common.Memory:
				if cwp.collectResource(common.MemoryRequests, ss, common.MiB[float64]) {
					c.memRequest = common.IntMiB(value)
				}
			case common.Cpu:
				if cwp.collectResource(common.CpuRequests, ss, common.MCores[float64]) {
					c.cpuRequest = common.IntMCores(value)
				}
			case common.NvidiaGpuResource:
				if common.GetGpuExporterType(range5Min, cluster) == common.Dcgm && cwp.collectResource(common.GpuRequests, ss, nil) {
					c.gpuRequest = int(value)
					c.gpuRequestFloat = value
				}
			case common.EphemeralStorage:
				if cwp.collectResource(common.EphemeralStorageRequests, ss, nil) {
					c.ephemeralStorageRequest = common.IntMiB(value)
				}
			}
		case common.GpuRequest:
			if common.GetGpuExporterType(range5Min, cluster) == common.KubexGpu {
				if cwp.collectResource(common.GpuRequests, ss, nil) {
					c.gpuRequest = int(value)
					c.gpuRequestFloat = value
				}
				getKubexGpuSharingStrategy(ss, cluster, c)
			}
		case common.GpuLimit:
			if common.GetGpuExporterType(range5Min, cluster) == common.KubexGpu {
				if cwp.collectResource(common.GpuLimits, ss, nil) {
					c.gpuLimit = int(value)
					c.gpuLimitFloat = value
				}
				getKubexGpuSharingStrategy(ss, cluster, c)
			}
		case common.Memory:
			c.memory = common.IntMiB(value)
			// skip an extra call to getContainerMetricString
			addToLabelMap(ss.Metric, c.labelMap, excludeNodeLabel)
		case common.GpuMemoryTotal:
			if len(ss.Values) > 0 {
				pod := common.GetValue(ss, common.Pod)
				if c.gpuMemoryByPod == nil {
					c.gpuMemoryByPod = make(map[string]*gpuMemoryCapacity)
				}
				capacity := c.gpuMemoryByPod[pod]
				if capacity == nil || (capacity.source != mh.gpuExporter && mh.gpuExporter == common.KubexGpu) {
					capacity = &gpuMemoryCapacity{source: mh.gpuExporter, byTime: make(map[model.Time]int)}
					c.gpuMemoryByPod[pod] = capacity
				}
				if capacity.source == mh.gpuExporter {
					for _, sample := range ss.Values {
						capacity.byTime[sample.Timestamp] += int(sample.Value)
						if sample.Timestamp > capacity.latest {
							capacity.latest = sample.Timestamp
						}
					}
				}
			}
			// also get the GPU model name && sharing strategy
			switch common.GetGpuExporterType(range5Min, cluster) {
			case common.Dcgm:
				concatenateValue(ss, common.ModelName, &c.gpuModel, nil, nil)
				np := &nodeProvider{cluster: cluster}
				concatenateValue(ss, common.Node, &c.gpuSharingStrategy, np.getGpuSharingStrategy, nil)
			case common.KubexGpu:
				concatenateValue(ss, common.GpuModel, &c.gpuModel, nil, nil)
			}
		case common.CpuLimit:
			if cwp.collectResource(common.CpuLimits, ss, common.MCores[float64]) {
				c.cpuLimit = common.IntMCores(value)
			}
		case common.CpuRequest:
			if cwp.collectResource(common.CpuRequests, ss, common.MCores[float64]) {
				c.cpuRequest = common.IntMCores(value)
			}
		case common.MemLimit:
			if cwp.collectResource(common.MemoryLimits, ss, common.MiB[float64]) {
				c.memLimit = common.IntMiB(value)
			}
		case common.MemRequest:
			if cwp.collectResource(common.MemoryRequests, ss, common.MiB[float64]) {
				c.memRequest = common.IntMiB(value)
			}
		case restarts:
			c.restarts += int(value)
		case powerSt:
			if len(ss.Values) > 0 {
				last := ss.Values[len(ss.Values)-1]
				state := powerState(value)
				if c.powerState == common.UnknownValue || last.Timestamp > c.powerSampleTime ||
					(last.Timestamp == c.powerSampleTime && state > c.powerState) {
					c.powerState, c.powerSampleTime = state, last.Timestamp
				}
			}
		case runtime:
			var lang string
			if lang, ok = common.GetLabelValue(ss, common.TelemetrySdkLanguage); ok {
				c.runtimes.addRuntime(&Runtime{Name: lang})
				addToLabelMap(model.Metric{runtimeLabel: model.LabelValue(lang)}, c.labelMap, nil)
			}
		case jvmRuntimeInfo:
			version, _ := common.GetLabelValue(ss, versionLabel)
			runtimeName, _ := common.GetLabelValue(ss, nameLabel)
			description, _ := common.GetLabelValue(ss, descLabel)
			vendor, _ := common.GetLabelValue(ss, vendorLabel)
			rtp := RuntimeProcessFields{}
			if rtpp, _ := parseProcessRuntimeFields(ss); rtpp != nil {
				rtp = *rtpp
			}
			rt := &Runtime{
				Name:    JvmRuntimeName,
				Version: version,
				RuntimeDetails: &RuntimeDetailsDTO{
					Type: JvmRuntimeName,
					Data: &JvmRuntimeDetails{
						RuntimeProcessFields: rtp,
						Description:          description,
						Name:                 runtimeName,
						Vendor:               vendor,
						heapInitMib:          common.UnknownValueFloat,
						heapMaxMib:           common.UnknownValueFloat,
					},
				},
			}
			c.runtimes.updateRuntime(rt)
			addToLabelMap(model.Metric{runtimeLabel: model.LabelValue(JvmRuntimeName)}, c.labelMap, nil)
		case heapInit:
			if rt, f := c.runtimes.getRuntime(JvmRuntimeName); f {
				if jrtd, isJvm := jvmRuntimeDetails(rt); isJvm {
					jrtd.heapInitMib = common.MiB(value)
				}
			}
		case heapMax:
			if rt, f := c.runtimes.getRuntime(JvmRuntimeName); f {
				if jrtd, isJvm := jvmRuntimeDetails(rt); isJvm {
					jrtd.heapMaxMib = common.MiB(value)
				}
			}
		}
	}
}

type gpuMemoryCapacity struct {
	source string
	byTime map[model.Time]int
	latest model.Time
}

func getKubexGpuSharingStrategy(ss *model.SampleStream, cluster string, c *container) {
	if gat, f := ss.Metric["gpu_allocation_type"]; f && gat == "KaiScheduler" {
		c.gpuSharingStrategy = kaiScheduler
	} else {
		np := &nodeProvider{cluster: cluster}
		concatenateValue(ss, common.Node, &c.gpuSharingStrategy, np.getGpuSharingStrategy, nil)
	}
}

type valueFunc func(string) string
type equalFunc includeFunc

type nodeProvider struct {
	cluster string
}

func (np *nodeProvider) getGpuSharingStrategy(name string) string {
	return node.GetNodeGpuSharingStrategy(np.cluster, name)
}

func concatenateValue(ss *model.SampleStream, labelName string, value *string, vf valueFunc, ef equalFunc) {
	if v, f := common.GetLabelValue(ss, labelName); f {
		if vf != nil {
			v = vf(v)
		}
		if v == common.Empty {
			return
		}
		if ef == nil {
			ef = strings.EqualFold
		}
		ms := strings.Split(*value, common.Or)
		f = false
		for _, m := range ms {
			if f = ef(m, v); f {
				break
			}
		}
		if !f {
			if len(ms) == 1 && ms[0] == common.Empty {
				ms = nil
			}
			ms = append(ms, v)
			sort.Strings(ms)
			*value = strings.Join(ms, common.Or)
		}
	}
}

func getContainerMetricString(cluster string, result model.Matrix) {
	for _, ss := range result {
		if c, _, ok := getContainer(cluster, ss); ok {
			addToLabelMap(ss.Metric, c.labelMap, excludeNodeLabel)
		}
	}
}

func getNamespaceAndValue(th *typeHolder, cluster string, ss *model.SampleStream) (nsName string, ns *namespace, value string, ok bool) {
	var ln string
	if th != nil {
		ln = th.getTypeLabelName()
	}
	hasLabel := ln != common.Empty
	var lns []string
	if hasLabel {
		lns = []string{ln}
	}
	var values map[string]string
	nsName, ns, values, ok = getNamespaceAndValues(lns, cluster, ss)
	if ok && hasLabel {
		value = values[ln]
	}
	return
}

func getNamespaceAndValues(lns []string, cluster string, ss *model.SampleStream) (nsName string, ns *namespace, values map[string]string, ok bool) {
	names := append([]string{common.Namespace}, lns...)
	if values, ok = common.GetLabelsValues(ss, names); !ok {
		return
	}
	nsName = values[common.Namespace]
	if cluster != common.Empty {
		if ns, ok = namespaces[cluster][nsName]; !ok {
			return
		}
	}
	return
}

func isRelevant(cluster, nsName string, oid *objectId) (b bool) {
	if oid != nil {
		b = oid.kind == common.Pod || detectedOwners[cluster][oid.Key(nsName)]
	}
	return
}

func (th *typeHolder) getObject(cluster string, ss *model.SampleStream, requiresSameObject bool) (nsName string, obj *k8sObject, ok bool) {
	var ns *namespace
	var value string
	if nsName, ns, value, ok = getNamespaceAndValue(th, cluster, ss); ok {
		obj, ok = getObject(cluster, nsName, th.typeName, value, ns, requiresSameObject)
	}
	return
}

func getObject(cluster, nsName, kind, name string, ns *namespace, requiresSameObject bool) (obj *k8sObject, ok bool) {
	oid := &objectId{kind: kind, name: name}
	if ok = isRelevant(cluster, nsName, oid); ok {
		if obj, ok = getOwner(cluster, nsName, ns, oid); ok && requiresSameObject {
			ok = obj.kind == oid.kind && obj.name == oid.name
		}
	}
	return
}

type objectMetricHolder struct {
	*metricHolder
	*typeHolder
}

func (omh *objectMetricHolder) getObjectMetric(cluster string, result model.Matrix) {
	for _, ss := range result {
		nsName, obj, ok := omh.getObject(cluster, ss, metricRequireSameObject[omh.metric])
		if !ok {
			continue
		}
		value := common.LastValue(ss)
		int64Value := int64(value)
		switch omh.metric {
		case common.CurrentSizeName:
			// need to set the maximum value
			obj.currentSize = int(int64Value)
			cwp := &containerWorkloadProducer{cluster: cluster, nsName: nsName, obj: obj}
			common.WriteWorkload(cwp, containerWorkloadWriters, common.CurrentSize, ss, nil)
		case createTime:
			obj.createTime = time.Unix(int64Value, 0)
		case qosClass:
			// as we set a single value as an attribute, set the maximum value we find
			qosClassValue := string(ss.Metric[model.LabelName(qosClassLabel)])
			if cmpQosClasses(qosClassValue, obj.qosClass) > 0 {
				obj.qosClass = qosClassValue
			}
		default:
			common.AddToLabelMap(omh.metric, strconv.FormatInt(int64Value, 10), obj.labelMap)
		}
	}
}

func (omh *objectMetricHolder) getObjectMetricByOwnerKind(cluster string, result model.Matrix) {
	for _, ss := range result {
		if kind, ok := common.GetLabelValue(ss, ownerKind); ok && kind != common.Empty {
			owner := &objectMetricHolder{omh.metricHolder, &typeHolder{typeName: strings.ToLower(kind), typeLabel: ownerName}}
			owner.getObjectMetric(cluster, model.Matrix{ss})
		}
	}
}

type hpaMetricHolder struct {
	*objectMetricHolder
}

func (hmh *hpaMetricHolder) query(suffix ...string) string {
	return common.SnakeCase(append([]string{kube, hmh.getTypeLabelName()}, suffix...)...)
}

func (th *typeHolder) getObjectMetricStringIncludeAll(cluster string, result model.Matrix) {
	th.getObjectMetricStringInclude(cluster, result, nil)
}

func (th *typeHolder) getObjectMetricString(cluster string, result model.Matrix) {
	// https://github.com/kubernetes/kube-state-metrics/issues/1927
	// only in kube_pod_info node label is overridden with the true value
	th.getObjectMetricStringInclude(cluster, result, excludeNodeLabel)
}

func (th *typeHolder) getObjectMetricStringInclude(cluster string, result model.Matrix, f includeFunc) {
	for _, ss := range result {
		_, obj, ok := th.getObject(cluster, ss, false)
		if !ok {
			continue
		}
		addToLabelMap(ss.Metric, obj.labelMap, f)
	}
}

func addToLabelMap(m model.Metric, labelMap map[string]string, f includeFunc) {
	for ln, lv := range m {
		k := string(ln)
		v := string(lv)
		if f == nil || f(k, v) {
			common.AddToLabelMap(k, v, labelMap)
		}
	}
}

const (
	scale  = "scale"
	target = "target"
	ref    = "ref"
)

var (
	scaleTargetRef = common.JoinNoSep(scale, target, ref)
	strKind        = common.SnakeCase(scaleTargetRef, common.Kind)
	strName        = common.SnakeCase(scaleTargetRef, common.Name)
	hpaTargets     = []string{common.Deployment, common.StatefulSet, common.ReplicaSet, common.ReplicationController, common.Rollout, common.DeploymentConfig}
)

func newHpa(obj *k8sObject, name, metricName, metricTargetType string, metricTargetValue float64, containerName string, ts model.Time) *hpa {
	var targetMetrics []*hpaTargetMetric
	if metricName != common.Empty || metricTargetType != common.Empty || metricTargetValue != common.UnknownValueFloat {
		targetMetrics = []*hpaTargetMetric{{Name: metricName, Type: metricTargetType, Value: metricTargetValue, container: containerName, ts: ts}}
	}
	h := &hpa{
		obj:               obj,
		name:              name,
		metricName:        metricName,
		metricTargetType:  metricTargetType,
		metricTargetValue: metricTargetValue,
		targetMetrics:     targetMetrics,
		labels:            make(map[string]string),
	}
	if obj != nil {
		obj.hpa = h
	}
	return h
}

func (h *hpa) isClassified() bool {
	return h.obj != nil
}

func (h *hpa) addToLabelMap(ss *model.SampleStream) {
	addToLabelMap(ss.Metric, h.labels, excludeNodeLabel)
}

func (h *hpa) getGlobalMap() hpaMap {
	return hpaMaps[h.isClassified()]
}

func (h *hpa) addHpa(cluster, nsName, hpaValue string) {
	m := h.getGlobalMap()
	if m[cluster] == nil {
		m[cluster] = make(map[string]map[string]*hpa)
	}
	if m[cluster][nsName] == nil {
		m[cluster][nsName] = make(map[string]*hpa)
	}
	m[cluster][nsName][hpaValue] = h
}

func (h *hpa) merge(metricName, metricTargetType string, metricTargetValue float64, containerName string, ts model.Time) {
	var f bool
	for _, tm := range h.targetMetrics {
		if tm.Name == metricName && tm.Type == metricTargetType && tm.container == containerName {
			if ts > tm.ts {
				tm.Value = metricTargetValue
				tm.ts = ts
				if len(h.targetMetrics) == 1 {
					h.metricTargetValue = metricTargetValue
				}
			}
			return
		}
		if tm.Name == metricName {
			f = true
		}
	}
	h.targetMetrics = append(h.targetMetrics, &hpaTargetMetric{Name: metricName, Type: metricTargetType, Value: metricTargetValue, container: containerName, ts: ts})
	if !f {
		names := []string{h.metricName, metricName}
		h.metricName = common.Join(hpaSeparator, names...)
		// need to reset type and value
		h.metricTargetType = common.Empty
		h.metricTargetValue = common.UnknownValueFloat
	}
}

func findHpa(cluster, nsName, hpaName string) (h *hpa, ok bool) {
	for _, m := range hpaMaps {
		if h, ok = m[cluster][nsName][hpaName]; ok {
			break
		}
	}
	return
}

func (th *typeHolder) getHpa(cluster string, result model.Matrix) {
	hpaLabel := th.getTypeLabelName()
	type hpaKey struct{ ns, name string }
	latestTs := make(map[hpaKey]model.Time)
	for _, ss := range result {
		nsName, _, values, ok := getNamespaceAndValues([]string{hpaLabel}, common.Empty, ss)
		if !ok {
			continue
		}
		key := hpaKey{nsName, values[hpaLabel]}
		if ts := common.LastTimestamp(ss); ts > latestTs[key] {
			latestTs[key] = ts
		}
	}
	for _, ss := range result {
		nsName, _, values, ok := getNamespaceAndValues([]string{strKind, strName, hpaLabel, metricNameLabel, metricTargetTypeLabel}, common.Empty, ss)
		if !ok {
			continue
		}
		ts := common.LastTimestamp(ss)
		if ts < latestTs[hpaKey{nsName, values[hpaLabel]}] {
			continue
		}
		kind := strings.ToLower(values[strKind])
		name := values[strName]
		oid := &objectId{kind: kind, name: name}
		var obj *k8sObject
		if ns := namespaces[cluster][nsName]; ns != nil {
			obj = ns.objects[oid.Key(nsName)]
		}
		if obj == nil {
			common.LogCluster(1, common.Warn, common.ClusterFormat+" failed to find HPA scale target reference of kind %s and name %s in namespace %s", cluster, true, cluster, kind, name, nsName)
		}
		metricTargetValue := common.LastValue(ss)
		// some custom HPA metrics coming from keda or Dynatrace may have commas and/or double quotes
		metricName := strings.ReplaceAll(strings.ReplaceAll(values[metricNameLabel], common.Comma, common.Underscore), common.DoubleQuote, common.Empty)
		metricTargetType := strings.ReplaceAll(strings.ReplaceAll(values[metricTargetTypeLabel], common.Comma, common.Underscore), common.DoubleQuote, common.Empty)
		containerName := common.GetValue(ss, common.ExportedContainer)
		if containerName == common.Empty {
			containerName = common.GetValue(ss, common.Container)
		}
		var h *hpa
		if h, ok = findHpa(cluster, nsName, values[hpaLabel]); ok {
			h.merge(metricName, metricTargetType, metricTargetValue, containerName, ts)
		} else {
			h = newHpa(obj, values[hpaLabel], metricName, metricTargetType, metricTargetValue, containerName, ts)
			h.addHpa(cluster, nsName, values[hpaLabel])
		}
		h.addToLabelMap(ss)
	}
}

func (th *typeHolder) getHpaMetricString(cluster string, result model.Matrix) {
	for _, ss := range result {
		nsName, _, hpaValue, ok := getNamespaceAndValue(th, common.Empty, ss)
		if !ok {
			continue
		}
		var h *hpa
		h, ok = findHpa(cluster, nsName, hpaValue)
		if !ok {
			// try to guess the HPA target, assuming the HPA will have the same name as the target
			if ns := namespaces[cluster][nsName]; ns != nil {
				oid := &objectId{name: hpaValue}
				for _, trg := range hpaTargets {
					oid.kind = trg
					if obj := ns.objects[oid.Key(nsName)]; obj != nil {
						h = newHpa(obj, hpaValue, common.Empty, common.Empty, common.UnknownValueFloat, common.Empty, 0)
						break
					}
				}
			}
			if h == nil {
				// no luck finding target
				h = newHpa(nil, hpaValue, common.Empty, common.Empty, common.UnknownValueFloat, common.Empty, 0)
			}
			h.addHpa(cluster, nsName, hpaValue)
		}
		h.addToLabelMap(ss)
	}
}

var resourceHolder = &typeHolder{typeName: common.Resource}

func getNamespaceLimits(cluster string, result model.Matrix) {
	for _, ss := range result {
		_, ns, resource, ok := getNamespaceAndValue(resourceHolder, cluster, ss)
		if !ok {
			continue
		}
		value := common.LastValue(ss)
		switch resource {
		case common.RequestsCpu, common.Cpu:
			ns.cpuRequest = common.IntMCores(value)
		case common.LimitsCpu:
			ns.cpuLimit = common.IntMCores(value)
		case common.RequestsMem, common.Memory:
			ns.memRequest = common.IntMiB(value)
		case common.LimitsMem:
			ns.memLimit = common.IntMiB(value)
		case common.CountPods, common.Pods:
			ns.podsLimit = int(value)
		default:
		}
	}
}

func getNamespaceMetricString(cluster string, result model.Matrix) {
	for _, ss := range result {
		_, ns, _, ok := getNamespaceAndValue(nil, cluster, ss)
		if !ok {
			continue
		}
		for k, v := range ss.Metric {
			common.AddToLabelMap(string(k), string(v), ns.labelMap)
		}
	}
}

func newAggregatorWorkloadMetricHolder(aggregator string, aggregatorAsSuffix, workloadSuffix bool, metricName string) *common.WorkloadMetricHolder {
	var ne []string
	if aggregatorAsSuffix {
		ne = []string{metricName, aggregator}
	} else {
		ne = []string{aggregator, metricName}
	}
	wmh := common.NewWorkloadMetricHolder(ne...)
	if workloadSuffix {
		ne = append(ne, common.Workload)
		wmh = wmh.OverrideFileName(ne...)
	}
	return wmh
}

type baseWorkloadQuery struct {
	metricName string
	baseQuery  string
	aggSuffix  string
}
type workloadQuery struct {
	baseWorkloadQuery
	hasSuffix          bool
	aggregatorAsSuffix bool
	aggregators        map[string]string
	aggregatorNames    map[string]string
	groupClauses       map[string]*queryProcessorBuilder
}

func (th *typeHolder) containerFields(cluster string, fields []string) (cf []string, ok bool) {
	ctrIdx := containerIdx
	hasOwnerKind := th != nil && th.typeName != common.Empty
	if !hasOwnerKind {
		ctrIdx++
	}
	if len(fields) < ctrIdx+1 {
		return
	}
	for _, field := range fields {
		if field == common.Empty {
			return
		}
	}
	nsName := fields[nsIdx]
	var ns *namespace
	if ns, ok = namespaces[cluster][nsName]; !ok {
		return
	}
	var objKind string
	if hasOwnerKind {
		objKind = th.typeName
	} else {
		objKind = strings.ToLower(fields[ctrIdx-1])
	}
	var owner *k8sObject
	if owner, ok = getObject(cluster, nsName, objKind, fields[podIdx], ns, !hasOwnerKind); ok {
		if _, ok = owner.containers[fields[ctrIdx]]; ok {
			cf = append([]string{nsName, owner.name, getOwnerKindValue(owner.kind)}, fields[ctrIdx:]...)
		}
	}
	return
}

func workloadQueryString(aggregator, baseQuery, aggSuffix, groupClause string) string {
	return fmt.Sprintf("%s((%s%s)%s", aggregator, baseQuery, aggSuffix, groupClause)
}

func getWorkload(wq *workloadQuery) {
	for aggregator, aggSuffix := range wq.aggregators {
		var agg string
		if agg, _ = wq.aggregatorNames[aggregator]; agg == common.Empty {
			agg = aggregator
		}
		wmh := newAggregatorWorkloadMetricHolder(agg, wq.aggregatorAsSuffix, wq.hasSuffix, wq.metricName)
		queries := make(map[string]*common.QueryProcessor, len(wq.groupClauses))
		for groupClause, qpb := range wq.groupClauses {
			query := workloadQueryString(aggregator, wq.baseQuery, aggSuffix, groupClause)
			queries[query] = qpb.getQueryProcessor()
		}
		wmh.GetWorkloadQueryVariants(1, queries, common.ContainerEntityKind)
	}
}

func hpaStatusConditionLabelFilter() string {
	return fmt.Sprintf(`{%s="%v", %s="%v"}`, status, true, condition, scalingLimited)
}

func hpaTargetMetricLabelFilter(metricName, metricTargetType string) string {
	return fmt.Sprintf(`{%s="%s", %s="%s"}`, metricNameLabel, metricName, metricTargetTypeLabel, metricTargetType)
}

type hpaWorkloadQuery struct {
	queryContext       string
	querySubject       []string
	metricNameSuffixes []string
}

var (
	hpaPrefix      = []string{common.Hpa}
	hpaExtraPrefix = []string{common.Hpa, common.Extra}
)

var targetMetricSubject = [2]string{target, common.Metric}

func (hwq *hpaWorkloadQuery) getWorkload(hmh *hpaMetricHolder, labelFilter string) {
	csvHeaderFormat, f := common.GetCsvHeaderFormat(common.HpaEntityKind, common.Metric)
	if !f {
		common.LogError(fmt.Errorf("no CSV header format found"), common.EntityFormat)
		return
	}
	// reset the workload for ALL HPAs
	for _, hMap := range hpaMaps {
		for _, cluster := range hMap {
			for _, ns := range cluster {
				for _, h := range ns {
					h.workload = nil
				}
			}
		}
	}
	mn := hpaPrefix
	xfn := hpaExtraPrefix
	if len(hwq.querySubject) != 2 || targetMetricSubject != ([2]string)(hwq.querySubject) {
		mn = append(mn, hwq.querySubject...)
		xfn = append(xfn, hwq.querySubject...)
	}
	mn = append(mn, hwq.metricNameSuffixes...)
	xfn = append(xfn, hwq.metricNameSuffixes...)
	swmh := common.NewWorkloadMetricHolder(mn...)
	xwmh := common.NewWorkloadMetricHolder(mn...).OverrideFileName(xfn...)
	wmhs := map[bool]*common.WorkloadMetricHolder{true: swmh, false: xwmh}
	q := append([]string{hwq.queryContext}, hwq.querySubject...)
	query := fmt.Sprintf("max by (%s,%s) (%s%s)", common.Namespace, hmh.typeHolder.getTypeLabelName(), hmh.query(q...), labelFilter)
	_, _ = common.CollectAndProcessMetric(query, common.TimeRange(), func(cluster string, result model.Matrix) {
		for _, ss := range result {
			if nsName, _, hpaValue, ok := getNamespaceAndValue(hmh.typeHolder, common.Empty, ss); ok {
				if h, ok := findHpa(cluster, nsName, hpaValue); ok {
					h.workload = append(h.workload, ss.Values...)
				}
			}
		}
	})
	for isClassified, hMap := range hpaMaps {
		wmh := wmhs[isClassified]
		for clName, cluster := range hMap {
			var file *os.File
			for nsName, ns := range cluster {
				for hpaName, h := range ns {
					if len(h.workload) == 0 {
						continue
					}
					if file == nil {
						file = common.InitWorkloadFile(clName, wmh.GetFileName(), hpaWorkloadEntityTypes[isClassified], csvHeaderFormat, wmh.GetMetricName())
						if file == nil {
							break
						}
					}
					var fieldSet [][]string
					if isClassified {
						for cName := range h.obj.containers {
							fieldSet = append(fieldSet, []string{nsName, h.obj.name, getOwnerKindValue(h.obj.kind), cName, hpaName})
						}
					} else {
						fieldSet = append(fieldSet, []string{nsName, common.Empty, common.Empty, common.Empty, hpaName})
					}
					for _, fields := range fieldSet {
						if err := common.WriteValues(file, clName, common.JoinComma(fields...), h.workload, nil); err != nil {
							common.LogError(err, common.ClusterFileFormat, clName, wmh.GetFileName())
						}
					}
				}
			}
			if file != nil {
				if err := file.Close(); err != nil {
					common.LogError(err, common.ClusterFileFormat, clName, wmh.GetFileName())
				}
			}
		}
	}
}

type containerWorkloadProducer struct {
	cluster string
	nsName  string
	obj     *k8sObject
	c       *container
}

func (cwp *containerWorkloadProducer) GetCluster() string {
	return cwp.cluster
}

func (cwp *containerWorkloadProducer) GetEntityKind() string {
	return common.ContainerEntityKind
}

func (cwp *containerWorkloadProducer) GetRowPrefixes() (rps []string) {
	if cwp.c == nil {
		for cName := range cwp.obj.containers {
			rps = append(rps, cwp.getRowPrefix(cName))
		}
	} else {
		rps = append(rps, cwp.getRowPrefix(cwp.c.name))
	}
	return
}

func (cwp *containerWorkloadProducer) ShouldWrite(string) bool {
	return true
}

type resourceWorkload struct {
	values  map[model.Time]model.SampleValue
	latest  model.SamplePair
	convert common.ConvFunc[float64]
}

func (cwp *containerWorkloadProducer) collectResource(metric *common.WorkloadMetricHolder, stream *model.SampleStream, convert common.ConvFunc[float64]) bool {
	if len(stream.Values) == 0 {
		return false
	}
	c := cwp.c
	if c.resources == nil {
		c.resources = make(map[*common.WorkloadMetricHolder]*resourceWorkload)
	}
	workload := c.resources[metric]
	if workload == nil {
		workload = &resourceWorkload{values: make(map[model.Time]model.SampleValue), convert: convert}
		c.resources[metric] = workload
	}
	// During a rollout, keep the largest configured value at each timestamp.
	last := stream.Values[len(stream.Values)-1]
	useForAttribute := len(workload.values) == 0 || last.Timestamp > workload.latest.Timestamp ||
		(last.Timestamp == workload.latest.Timestamp && last.Value > workload.latest.Value)
	for _, sample := range stream.Values {
		if previous, exists := workload.values[sample.Timestamp]; !exists || sample.Value > previous {
			workload.values[sample.Timestamp] = sample.Value
		}
	}
	if useForAttribute {
		workload.latest = last
	}
	return useForAttribute
}

func writeResourceWorkloads() {
	for cluster, clusterNamespaces := range namespaces {
		for namespaceName, ns := range clusterNamespaces {
			for _, owner := range ns.objects {
				for _, c := range owner.containers {
					producer := &containerWorkloadProducer{cluster: cluster, nsName: namespaceName, obj: owner, c: c}
					for metric, workload := range c.resources {
						stream := &model.SampleStream{Values: make([]model.SamplePair, 0, len(workload.values))}
						for timestamp, value := range workload.values {
							stream.Values = append(stream.Values, model.SamplePair{Timestamp: timestamp, Value: value})
						}
						sort.Slice(stream.Values, func(i, j int) bool { return stream.Values[i].Timestamp < stream.Values[j].Timestamp })
						common.WriteWorkload(producer, containerWorkloadWriters, metric, stream, workload.convert)
					}
					c.resources = nil
				}
			}
		}
	}
}

func (cwp *containerWorkloadProducer) getRowPrefix(cName string) string {
	return fmt.Sprintf("%s,%s,%s,%s,%s", cwp.cluster, cwp.nsName, cwp.obj.name, getOwnerKindValue(cwp.obj.kind), common.ReplaceColons(cName))
}
