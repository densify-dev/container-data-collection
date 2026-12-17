package container

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/densify-dev/container-data-collection/internal/common"
	v1 "github.com/prometheus/client_golang/api/prometheus/v1"
	"github.com/prometheus/common/model"
)

type namespace struct {
	objects                                               map[string]*k8sObject
	cpuLimit, cpuRequest, memLimit, memRequest, podsLimit int
	labelMap                                              map[string]string
}

type objectId struct {
	kind string
	name string
}

func (oid *objectId) String() string {
	return oid.Key(common.Empty)
}

func (oid *objectId) Key(nsName string) (s string) {
	if oid != nil {
		elements := []string{oid.kind, oid.name}
		if nsName != common.Empty {
			elements = append(elements, nsName)
		}
		s = key(elements...)
	}
	return
}

type ownership struct {
	directOwner   *objectId
	topLevelOwner *objectId
}

func newOwnership(kind, name string) *ownership {
	return &ownership{
		directOwner: &objectId{
			kind: strings.ToLower(kind),
			name: name,
		},
	}
}

func (o *ownership) getTopLevelOwner() (oid *objectId) {
	if o != nil {
		if oid = o.topLevelOwner; oid == nil {
			oid = o.directOwner
		}
	}
	return
}

type powerState int

const (
	terminated powerState = iota
	running
)

func (ps powerState) String() (s string) {
	switch ps {
	case terminated:
		s = common.Terminated
	case running:
		s = common.Running
	}
	return
}

type containerType int

const (
	regularContainer containerType = iota
	initStandardContainer
	initNativeSidecar
)

func (ct containerType) String() (s string) {
	switch ct {
	case regularContainer:
		s = common.Regular
	case initStandardContainer:
		s = common.StandardInit
	case initNativeSidecar:
		s = common.NativeSidecar
	}
	return
}

type QosClass int

const (
	_ QosClass = iota
	bestEffort
	burstable
	guaranteed
)

const (
	BestEffort = "BestEffort"
	Burstable  = "Burstable"
	Guaranteed = "Guaranteed"
)

func (qc QosClass) String() (s string) {
	switch qc {
	case bestEffort:
		s = BestEffort
	case burstable:
		s = Burstable
	case guaranteed:
		s = Guaranteed
	default:
		s = common.Empty
	}
	return
}

var qosClassRanks = initQosClassRanks()

func initQosClassRanks() map[string]int {
	qcr := make(map[string]int, guaranteed)
	for qc := bestEffort; qc <= guaranteed; qc++ {
		qcr[qc.String()] = int(qc)
	}
	return qcr
}

func cmpQosClasses(qc1, qc2 string) int {
	return qosClassRanks[qc1] - qosClassRanks[qc2]
}

// k8sObject is used to hold information related to the highest owner of any containers
type k8sObject struct {
	*objectId
	containers  map[string]*container
	currentSize int
	createTime  time.Time
	labelMap    map[string]string
	hpa         *hpa
	qosClass    string
}

// container is used to hold information related to containers
type container struct {
	memory,
	cpuLimit, cpuRequest,
	memLimit, memRequest,
	gpuLimit, gpuRequest,
	restarts,
	ephemeralStorageLimit, ephemeralStorageRequest int
	gpuLimitFloat, gpuRequestFloat float64
	powerState                     powerState
	powerSampleTime                model.Time
	resources                      map[*common.WorkloadMetricHolder]*resourceWorkload
	gpuMemoryByPod                 map[string]*gpuMemoryCapacity
	containerType                  containerType
	name                           string
	gpuModel, gpuSharingStrategy   string
	runtimes                       *Runtimes
	labelMap                       map[string]string
}

var nonContinuousKinds = map[string]bool{
	common.Pod:         true,
	common.Job:         true,
	common.CronJob:     true,
	common.AnalysisRun: true,
}

func (obj *k8sObject) isRunningRelevant() bool {
	return obj != nil && nonContinuousKinds[obj.kind]
}

type clusterOwnerships map[string]*ownership

type hpaTargetMetric struct {
	Name      string  `json:"name"`
	Type      string  `json:"type"`
	Value     float64 `json:"value"`
	container string
	ts        model.Time
}

func (htm *hpaTargetMetric) String() (s string) {
	if htm == nil {
		s = common.Nil
	} else {
		s = fmt.Sprintf("%s%s%s%s%.3f", htm.Name, common.Or, htm.Type, common.Or, htm.Value)
	}
	return
}

func (htm *hpaTargetMetric) Order() (n int) {
	switch strings.ToLower(htm.Name) {
	case common.Memory:
		n = 2
	case common.Cpu:
		n = 1
	}
	return
}

func cmpHpaTargetMetric(htm1, htm2 *hpaTargetMetric) (n int) {
	if htm1 == nil {
		if htm2 != nil {
			n = -1
		}
	} else {
		if htm2 == nil {
			n = 1
		} else {
			n = htm1.Order() - htm2.Order()
		}
	}
	return
}

type hpa struct {
	obj               *k8sObject
	name              string
	metricName        string
	metricTargetType  string
	metricTargetValue float64
	labels            map[string]string
	targetMetrics     []*hpaTargetMetric
	workload          []model.SamplePair
}

type hpaMap map[string]map[string]map[string]*hpa

var (
	namespaces       = make(map[string]map[string]*namespace)
	ownerships       = make(map[string]clusterOwnerships)
	detectedOwners   = make(map[string]map[string]bool)
	objectHpas       = make(hpaMap)
	unclassifiedHpas = make(hpaMap)
	hpaMaps          = map[bool]hpaMap{true: objectHpas, false: unclassifiedHpas}
)

func key(s ...string) string {
	return common.Join(idSep, s...)
}

type includeFunc func(key, value string) bool

type typeHolder struct {
	typeName  string
	typeLabel string
}

func (th *typeHolder) getTypeLabelName() (ln string) {
	if th.typeLabel != common.Empty {
		ln = th.typeLabel
	} else {
		ln = th.typeName
	}
	return
}

func (th *typeHolder) getObjectId(ss *model.SampleStream) (oid *objectId) {
	if values, ok := th.getValues(ss); ok {
		oid = &objectId{kind: values[common.Kind], name: values[common.Name]}
	}
	return
}

func (th *typeHolder) getKey(ss *model.SampleStream) (k string) {
	if values, ok := th.getValues(ss); ok {
		k = key(values[common.Kind], values[common.Name], values[common.Namespace])
	}
	return
}

func (th *typeHolder) getValues(ss *model.SampleStream) (values map[string]string, ok bool) {
	typeLabelName := th.getTypeLabelName()
	if _, _, values, ok = getNamespaceAndValues([]string{typeLabelName}, common.Empty, ss); ok {
		values[common.Kind] = th.typeName
		values[common.Name] = values[typeLabelName]
	}
	return
}

func excludeNodeLabel(key, _ string) bool {
	return key != common.Node
}

// typeHolder vars
var (
	pth            = &typeHolder{typeName: common.Pod}
	dth            = &typeHolder{typeName: common.Deployment}
	dcth           = &typeHolder{typeName: common.DeploymentConfig}
	rsth           = &typeHolder{typeName: common.ReplicaSet}
	rcth           = &typeHolder{typeName: common.ReplicationController}
	dsth           = &typeHolder{typeName: common.DaemonSet}
	ssth           = &typeHolder{typeName: common.StatefulSet}
	jth            = &typeHolder{typeName: common.Job, typeLabel: common.SnakeCase(common.Job, common.Name)}
	cjth           = &typeHolder{typeName: common.CronJob}
	hpath          = &typeHolder{typeName: common.Hpa, typeLabel: hpaFullName}
	oldhpath       = &typeHolder{typeName: common.Hpa}
	hpaTypeHolders = []*typeHolder{hpath, oldhpath}
)

var detectedOwnershipTypes = make(map[string]map[string]map[string]bool)

var ownerLabelNames = []string{ownerKind, ownerName}

func (th *typeHolder) getOwners(cluster string, result model.Matrix) {
	var co clusterOwnerships
	var f bool
	if co, f = ownerships[cluster]; !f {
		co = make(clusterOwnerships)
		ownerships[cluster] = co
	}
	var do map[string]bool
	if do, f = detectedOwners[cluster]; !f {
		do = make(map[string]bool)
		detectedOwners[cluster] = do
	}
	var ott map[string]map[string]bool
	if ott, f = detectedOwnershipTypes[th.typeName]; !f {
		ott = make(map[string]map[string]bool)
		detectedOwnershipTypes[th.typeName] = ott
	}
	for _, ss := range result {
		// don't pass cluster name as the cluster is not populated yet and we don't need the namespace
		if nsName, _, values, ok := getNamespaceAndValues(ownerLabelNames, common.Empty, ss); ok {
			if values[ownerKind] == common.Empty || values[ownerName] == common.Empty || values[ownerName] == "<none>" {
				continue
			}
			owShip := newOwnership(values[ownerKind], values[ownerName])
			ownedId := th.getObjectId(ss)
			if ownedId == nil {
				continue
			}
			ownedKey := ownedId.Key(nsName)
			co[ownedKey] = owShip
			if isRelevant(cluster, nsName, ownedId) {
				do[owShip.directOwner.Key(nsName)] = true
				var cott map[string]bool
				if cott, f = ott[cluster]; !f {
					cott = make(map[string]bool)
					ott[cluster] = cott
				}
				cott[owShip.directOwner.kind] = true
			}
		}
	}
	if len(co) == 0 {
		common.LogCluster(1, common.Info, noOwnersFoundFormat, cluster, true, cluster, common.Plural(th.typeName))
	}
}

func addContainerAndOwners(cluster string, result model.Matrix) {
	var co clusterOwnerships
	var f bool
	if co, f = ownerships[cluster]; !f {
		err := fmt.Errorf("failed to find ownerships for cluster %s", cluster)
		common.LogError(err, "internal error")
		return
	}
	var cl map[string]*namespace
	if cl, f = namespaces[cluster]; !f {
		cl = make(map[string]*namespace)
		namespaces[cluster] = cl
	}
	for _, ss := range result {
		nsName, podName, containerName, ok := containerLabelValues(ss)
		if !ok {
			continue
		}
		var ns *namespace
		if ns, f = cl[nsName]; !f {
			ns = &namespace{
				objects:    make(map[string]*k8sObject),
				cpuLimit:   common.UnknownValue,
				cpuRequest: common.UnknownValue,
				memLimit:   common.UnknownValue,
				memRequest: common.UnknownValue,
				podsLimit:  common.UnknownValue,
				labelMap:   make(map[string]string),
			}
			cl[nsName] = ns
		}
		var o *ownership
		podKey := key(common.Pod, podName, nsName)
		// get the direct owner (create one if there's none)
		if o, f = co[podKey]; f {
			var ows []*ownership
			// find the top-level owner
			for {
				if parent := co[key(o.directOwner.kind, o.directOwner.name, nsName)]; parent != nil && parent.directOwner.kind != common.Pod {
					ows = append(ows, o)
					o = parent
				} else {
					break
				}
			}
			for _, ow := range ows {
				ow.topLevelOwner = o.directOwner
			}
		} else {
			o = newOwnership(common.Pod, podName)
			co[podKey] = o
		}
		owner := o.getTopLevelOwner()
		ownerKey := owner.Key(nsName)
		var obj *k8sObject
		if obj, f = ns.objects[ownerKey]; !f {
			obj = &k8sObject{
				objectId:    owner,
				containers:  make(map[string]*container),
				currentSize: common.UnknownValue,
				labelMap:    make(map[string]string),
			}
			ns.objects[ownerKey] = obj
		}
		ct := regularContainer
		if restartPolicy, hasRestartPolicy := common.GetLabelValue(ss, restartPolicyLabel); hasRestartPolicy && restartPolicy == always {
			ct = initNativeSidecar
		}
		obj.containers[containerName] = &container{
			memory:                  common.UnknownValue,
			cpuLimit:                common.UnknownValue,
			cpuRequest:              common.UnknownValue,
			memLimit:                common.UnknownValue,
			memRequest:              common.UnknownValue,
			gpuLimit:                common.UnknownValue,
			gpuLimitFloat:           common.UnknownValueFloat,
			gpuRequest:              common.UnknownValue,
			gpuRequestFloat:         common.UnknownValueFloat,
			powerState:              common.UnknownValue,
			containerType:           ct,
			ephemeralStorageLimit:   common.UnknownValue,
			ephemeralStorageRequest: common.UnknownValue,
			name:                    containerName,
			labelMap:                make(map[string]string),
			runtimes:                initRuntimes(),
		}
	}
}

func getOwnerQuery(metricName string, owned bool) (query string) {
	// Azure Monitor does not support PromQL regex properly -
	// https://learn.microsoft.com/en-us/azure/azure-monitor/essentials/prometheus-api-promql#api-limitations
	// claims that "Query/series does not support regular expression filter".
	// In practice, it is supported, but with limitations;
	// e.g. regex with OR of an empty string like "<none>|" returns ALL label values i.s.o. "<none>" and the empty string only
	var binOp, logOp string
	if common.GetObservabilityPlatform() == common.AzureMonitorManagedPrometheus {
		if owned {
			binOp = "!="
			logOp = "and"
		} else {
			binOp = "="
			logOp = "or"
		}
		query = fmt.Sprintf(`%s{owner_name%s"<none>"} %s %s{owner_name%s""}`, metricName, binOp, logOp, metricName, binOp)
	} else {
		if owned {
			binOp = "!~"
		} else {
			binOp = "=~"
		}
		query = fmt.Sprintf(`%s{owner_name%s"<none>|"}`, metricName, binOp)
	}
	return
}

func initContainersQuery(extraLabels ...string) string {
	labels := append([]string{common.Container, common.Pod, common.Namespace}, extraLabels...)
	return fmt.Sprintf(`max(kube_pod_init_container_info{%s="%s"}) by (%s)`, restartPolicyLabel, always, common.JoinComma(labels...))
}

func restartsWorkloadBaseQuery(sampleRate uint64, terminatedFilter string) string {
	return fmt.Sprintf(`max((round(increase(kube_pod_container_status_restarts_total{}[%dm]),1))%s) by (pod,namespace,container) or (max((round(increase(kube_pod_init_container_status_restarts_total{}[%dm]),1))) by (pod,namespace,container) and (%s == 1))`,
		sampleRate, terminatedFilter, sampleRate, initContainersQuery())
}

var range5Min *v1.Range

const daemonSetSizeQuery = `max by (namespace,daemonset) (kube_daemonset_status_current_number_scheduled{}) or max by (namespace,daemonset) (kube_daemonset_status_number_available{})`

func containerPowerStateQuery(sampleRate uint64) string {
	const byUid = "namespace,pod,uid,container"
	const byContainerId = byUid + ",container_id"
	regular := fmt.Sprintf(`sum by (%s) (max by (%s) (sum_over_time(kube_pod_container_info{}[%dm]))) - max by (%s) (sum_over_time(kube_pod_container_status_terminated{}[%dm]) or sum_over_time(kube_pod_container_status_terminated_reason{}[%dm]) or sum_over_time(kube_pod_container_info{}[%dm])/100000)`,
		byUid, byContainerId, sampleRate, byUid, sampleRate, sampleRate, sampleRate)
	sidecar := fmt.Sprintf(`sum by (%s) (max by (%s) (sum_over_time(kube_pod_init_container_info{restart_policy="Always"}[%dm]))) - max by (%s) (sum_over_time(kube_pod_init_container_status_terminated{}[%dm]) or sum_over_time(kube_pod_init_container_status_terminated_reason{}[%dm]) or sum_over_time(kube_pod_init_container_info{}[%dm])/100000)`,
		byUid, byContainerId, sampleRate, byUid, sampleRate, sampleRate, sampleRate)
	return fmt.Sprintf(`max by (namespace,pod,container) (sgn(%s or %s))`, regular, sidecar)
}

// Metrics function to collect data related to containers.
func Metrics() {
	var query string
	var err error
	var n int

	range5Min = common.TimeRange()
	resetReplicationControllerOwners()

	common.DebugLogMemStats(1, "container data collection")
	// queries to gather hierarchy information for containers
	query = fmt.Sprintf(`sum(%s) by (namespace, pod, owner_name, owner_kind)`, getOwnerQuery("kube_pod_owner", true))
	if n, err = common.CollectAndProcessMetric(query, range5Min, pth.getOwners); err != nil || n == 0 {
		// error already handled
		return
	}
	query = fmt.Sprintf(`sum(%s) by (namespace, replicaset, owner_name, owner_kind)`, getOwnerQuery("kube_replicaset_owner", true))
	_, _ = common.CollectAndProcessMetric(query, range5Min, rsth.getOwners)
	query = fmt.Sprintf(`sum(%s) by (namespace, job_name, owner_name, owner_kind)`, getOwnerQuery("kube_job_owner", true))
	_, _ = common.CollectAndProcessMetric(query, range5Min, jth.getOwners)
	query = fmt.Sprintf(`max(%s) by (namespace, replicationcontroller, owner_name, owner_kind)`, replicationControllerOwnerSelector)
	_, _ = common.CollectAndProcessMetric(query, range5Min, rcth.getOwners)
	common.RegisterClusterQueryExclusion(noReplicationControllerOwners, excludeReplicationControllerQueries)
	query = fmt.Sprintf(`max(kube_pod_container_info{}) by (%s, %s, %s) or %s`, common.Container, common.Pod, common.Namespace, initContainersQuery(restartPolicyLabel))
	if n, err = common.CollectAndProcessMetric(query, range5Min, addContainerAndOwners); err != nil || n == 0 {
		// error already handled
		return
	}

	// container metrics
	common.DebugLogObjectMemStats(common.Container)
	containerWorkloadWriters.AddMetricWorkloadWriters(common.CurrentSize, common.CpuLimits, common.CpuRequests, common.MemoryLimits, common.MemoryRequests, common.GpuLimits, common.GpuRequests, common.EphemeralStorageRequests, common.EphemeralStorageLimits)

	mh := &metricHolder{}
	if common.HasBeylaExporter(range5Min) {
		mh.metric = runtime
		mh.isOTelMetric = true
		query = fmt.Sprintf("max(%s%s) by (%s, %s, %s ,%s ,%s)", common.SurveyInfo, common.Braces, common.SemconvNamespaceName, common.SemconvKind, common.SemconvOwnerName, common.SemconvContainerName, common.TelemetrySdkLanguage)
		_, _ = common.CollectAndProcessMetric(query, range5Min, mh.getContainerMetric)
		mh.isOTelMetric = false
	}

	getJvmAttributes(mh)

	mh.metric = common.Memory
	query = `container_spec_memory_limit_bytes{name!~"k8s_POD_.*"}`
	_, _ = common.CollectAndProcessMetric(query, range5Min, mh.getContainerMetric)

	if common.HasDcgmExporter(range5Min) {
		mh.metric = common.GpuMemoryTotal
		mh.gpuExporter = common.Dcgm
		query = fmt.Sprintf("sum(max by (namespace, pod, container, %s, %s, UUID, gpu, GPU_I_ID) (%s)) by (namespace, pod, container, %s, %s)",
			common.Node, common.ModelName,
			common.DcgmExporterLabelReplace(common.ExportedLabelsReplace("DCGM_FI_DEV_FB_USED{} + DCGM_FI_DEV_FB_FREE{}")),
			common.Node, common.ModelName)
		_, _ = common.CollectAndProcessMetric(query, range5Min, mh.getContainerMetric)
	}

	stsq := containerPowerStateQuery(common.Params.Collection.SampleRate)
	mh.metric = powerSt
	query = stsq
	_, _ = common.CollectAndProcessMetric(query, range5Min, mh.getContainerMetric)

	fstsq := fmt.Sprintf(" unless on (namespace,pod,container) (%s == 0)", stsq)
	mh.metric = common.Limits
	query = fmt.Sprintf("max(kube_pod_container_resource_limits{}%s) by (pod,namespace,container,resource) or max(kube_pod_init_container_resource_limits{}) by (pod,namespace,container,resource)", fstsq)
	if n, err = common.CollectAndProcessMetric(query, range5Min, mh.getContainerMetric); err != nil || n < common.NumClusters() {
		mh.metric = common.CpuLimit
		query = fmt.Sprintf("max(kube_pod_container_resource_limits_cpu_cores{}%s) by (pod,namespace,container)", fstsq)
		_, _ = common.CollectAndProcessMetric(query, range5Min, mh.getContainerMetric)
		mh.metric = common.MemLimit
		query = fmt.Sprintf("max(kube_pod_container_resource_limits_memory_bytes{}%s) by (pod,namespace,container)", fstsq)
		_, _ = common.CollectAndProcessMetric(query, range5Min, mh.getContainerMetric)
	}

	mh.metric = common.Requests
	query = fmt.Sprintf("max(kube_pod_container_resource_requests{}%s) by (pod,namespace,container,resource) or max(kube_pod_init_container_resource_requests{}) by (pod,namespace,container,resource)", fstsq)
	if n, err = common.CollectAndProcessMetric(query, range5Min, mh.getContainerMetric); err != nil || n < common.NumClusters() {
		mh.metric = common.CpuRequest
		query = fmt.Sprintf("max(kube_pod_container_resource_requests_cpu_cores{}%s) by (pod,namespace,container)", fstsq)
		_, _ = common.CollectAndProcessMetric(query, range5Min, mh.getContainerMetric)
		mh.metric = common.MemRequest
		query = fmt.Sprintf("max(kube_pod_container_resource_requests_memory_bytes{}%s) by (pod,namespace,container)", fstsq)
		_, _ = common.CollectAndProcessMetric(query, range5Min, mh.getContainerMetric)
	}

	if common.HasKubexGpuExporter(range5Min) {
		mh.metric = common.GpuMemoryTotal
		mh.gpuExporter = common.KubexGpu
		query = fmt.Sprintf("(%s / %d)", makeKubexGpuQuery("kubex_gpu_container_memory_total_bytes", common.Sum, 0, common.Node, common.GpuModel), common.Mib)
		_, _ = common.CollectAndProcessMetric(query, range5Min, mh.getContainerMetric)

		// need to get limits & requests using specific queries
		mh.metric = common.GpuRequest
		query = fmt.Sprintf("max(%s%s) by (pod,namespace,container,node,gpu_allocation_type)", common.ExportedLabelsReplace("kubex_gpu_container_requests{}"), fstsq)
		_, _ = common.CollectAndProcessMetric(query, range5Min, mh.getContainerMetric)
		mh.metric = common.GpuLimit
		query = fmt.Sprintf("max(%s%s) by (pod,namespace,container,node,gpu_allocation_type)", common.ExportedLabelsReplace("kubex_gpu_container_limits{}"), fstsq)
		_, _ = common.CollectAndProcessMetric(query, range5Min, mh.getContainerMetric)
	}

	query = `kube_pod_container_info{} or kube_pod_init_container_info{restart_policy="Always"}`
	_, _ = common.CollectAndProcessMetric(query, range5Min, getContainerMetricString)

	// pod metrics
	common.DebugLogObjectMemStats(common.Pod)
	query = `kube_pod_info{}`
	_, _ = common.CollectAndProcessMetric(query, range5Min, pth.getObjectMetricStringIncludeAll)
	query = `kube_pod_labels{}`
	_, _ = common.CollectAndProcessMetric(query, range5Min, pth.getObjectMetricString)

	mh.metric = restarts
	query = `max(kube_pod_container_status_restarts_total{}) by (pod,namespace,container) or max(kube_pod_init_container_status_restarts_total{}) by (pod,namespace,container)`
	_, _ = common.CollectAndProcessMetric(query, range5Min, mh.getContainerMetric)

	mh.metric = createTime
	omh := &objectMetricHolder{metricHolder: mh, typeHolder: pth}
	query = `kube_pod_created{}`
	_, _ = common.CollectAndProcessMetric(query, range5Min, omh.getObjectMetric)

	mh.metric = qosClass
	query = `kube_pod_status_qos_class{} == 1`
	_, _ = common.CollectAndProcessMetric(query, range5Min, omh.getObjectMetric)

	// namespace metrics
	common.DebugLogObjectMemStats(common.Namespace)
	query = `kube_namespace_labels{}`
	_, _ = common.CollectAndProcessMetric(query, range5Min, getNamespaceMetricString)
	query = `kube_namespace_annotations{}`
	_, _ = common.CollectAndProcessMetric(query, range5Min, getNamespaceMetricString)
	// this is min as want to know what the most restrictive quota is if there are multiple.
	query = `min by (resource,namespace) (kube_resourcequota{type="hard",resource=~"limits[.](cpu|memory)"})` +
		` or label_replace(min by (namespace) (kube_resourcequota{type="hard",resource=~"cpu|requests[.]cpu"}), "resource", "requests.cpu", "resource", "^$")` +
		` or label_replace(min by (namespace) (kube_resourcequota{type="hard",resource=~"memory|requests[.]memory"}), "resource", "requests.memory", "resource", "^$")` +
		` or label_replace((min by (namespace) (kube_resourcequota{type="hard",resource="pods"}) or min by (namespace) (kube_resourcequota{type="hard",resource="count/pods"})), "resource", "pods", "resource", "^$")`
	_, _ = common.CollectAndProcessMetric(query, range5Min, getNamespaceLimits)

	// deployment metrics
	common.DebugLogObjectMemStats(common.Deployment)
	query = `kube_deployment_labels{}`
	_, _ = common.CollectAndProcessMetric(query, range5Min, dth.getObjectMetricString)

	omh.typeHolder = dth
	mh.metric = maxSurge
	query = `kube_deployment_spec_strategy_rollingupdate_max_surge{}`
	_, _ = common.CollectAndProcessMetric(query, range5Min, omh.getObjectMetric)
	mh.metric = maxUnavailable
	query = `kube_deployment_spec_strategy_rollingupdate_max_unavailable{}`
	_, _ = common.CollectAndProcessMetric(query, range5Min, omh.getObjectMetric)
	mh.metric = metadataGeneration
	query = `kube_deployment_metadata_generation{}`
	_, _ = common.CollectAndProcessMetric(query, range5Min, omh.getObjectMetric)
	mh.metric = createTime
	query = `kube_deployment_created{}`
	_, _ = common.CollectAndProcessMetric(query, range5Min, omh.getObjectMetric)

	// deploymentconfig metrics
	common.DebugLogObjectMemStats(common.DeploymentConfig)
	query = `openshift_deploymentconfig_labels{}`
	_, _ = common.CollectAndProcessMetric(query, range5Min, dcth.getObjectMetricString)
	omh.typeHolder = dcth
	mh.metric = maxSurge
	query = `openshift_deploymentconfig_spec_strategy_rollingupdate_max_surge{}`
	_, _ = common.CollectAndProcessMetric(query, range5Min, omh.getObjectMetric)
	mh.metric = maxUnavailable
	query = `openshift_deploymentconfig_spec_strategy_rollingupdate_max_unavailable{}`
	_, _ = common.CollectAndProcessMetric(query, range5Min, omh.getObjectMetric)
	mh.metric = metadataGeneration
	query = `openshift_deploymentconfig_metadata_generation{}`
	_, _ = common.CollectAndProcessMetric(query, range5Min, omh.getObjectMetric)
	mh.metric = createTime
	query = `openshift_deploymentconfig_created{}`
	_, _ = common.CollectAndProcessMetric(query, range5Min, omh.getObjectMetric)

	// replicaset metrics
	common.DebugLogObjectMemStats(common.ReplicaSet)
	query = `kube_replicaset_labels{}`
	_, _ = common.CollectAndProcessMetric(query, range5Min, rsth.getObjectMetricString)
	omh.typeHolder = rsth
	query = `kube_replicaset_created{}`
	_, _ = common.CollectAndProcessMetric(query, range5Min, omh.getObjectMetric)

	// replicationcontroller metrics
	common.DebugLogObjectMemStats(common.ReplicationController)
	omh.typeHolder = rcth
	query = `kube_replicationcontroller_created{}`
	_, _ = common.CollectAndProcessMetric(query, range5Min, omh.getObjectMetric)

	// daemonset metrics
	common.DebugLogObjectMemStats(common.DaemonSet)
	query = `kube_daemonset_labels{}`
	_, _ = common.CollectAndProcessMetric(query, range5Min, dsth.getObjectMetricString)
	omh.typeHolder = dsth
	query = `kube_daemonset_created{}`
	_, _ = common.CollectAndProcessMetric(query, range5Min, omh.getObjectMetric)

	// statefulset metrics
	common.DebugLogObjectMemStats(common.StatefulSet)
	query = `kube_statefulset_labels{}`
	_, _ = common.CollectAndProcessMetric(query, range5Min, ssth.getObjectMetricString)
	omh.typeHolder = ssth
	query = `kube_statefulset_created{}`
	_, _ = common.CollectAndProcessMetric(query, range5Min, omh.getObjectMetric)

	// job metrics
	common.DebugLogObjectMemStats(common.Job)
	query = `kube_job_info{} * on (namespace,job_name) group_left (owner_name) max(kube_job_owner{}) by (namespace, job_name, owner_name)`
	_, _ = common.CollectAndProcessMetric(query, range5Min, jth.getObjectMetricString)
	query = `kube_job_labels{} * on (namespace,job_name) group_left (owner_name) max(kube_job_owner{}) by (namespace, job_name, owner_name)`
	_, _ = common.CollectAndProcessMetric(query, range5Min, jth.getObjectMetricString)
	omh.typeHolder = jth
	mh.metric = specCompletions
	query = `kube_job_spec_completions{} * on (namespace,job_name) group_left (owner_name) max(kube_job_owner{}) by (namespace, job_name, owner_name)`
	_, _ = common.CollectAndProcessMetric(query, range5Min, omh.getObjectMetric)
	mh.metric = specParallelism
	query = `kube_job_spec_parallelism{} * on (namespace,job_name) group_left (owner_name) max(kube_job_owner{}) by (namespace, job_name, owner_name)`
	_, _ = common.CollectAndProcessMetric(query, range5Min, omh.getObjectMetric)
	mh.metric = statusCompletionTime
	query = `kube_job_status_completion_time{} * on (namespace,job_name) group_left (owner_name) max(kube_job_owner{}) by (namespace, job_name, owner_name)`
	_, _ = common.CollectAndProcessMetric(query, range5Min, omh.getObjectMetric)
	mh.metric = statusStartTime
	query = `kube_job_status_start_time{} * on (namespace,job_name) group_left (owner_name) max(kube_job_owner{}) by (namespace, job_name, owner_name)`
	_, _ = common.CollectAndProcessMetric(query, range5Min, omh.getObjectMetric)
	mh.metric = createTime
	query = `kube_job_created{}`
	_, _ = common.CollectAndProcessMetric(query, range5Min, omh.getObjectMetric)

	// cronjob metrics
	common.DebugLogObjectMemStats(common.CronJob)
	query = `kube_cronjob_labels{}`
	_, _ = common.CollectAndProcessMetric(query, range5Min, cjth.getObjectMetricString)
	query = `kube_cronjob_info{}`
	_, _ = common.CollectAndProcessMetric(query, range5Min, cjth.getObjectMetricString)
	omh.typeHolder = cjth
	mh.metric = nextScheduleTime
	query = `kube_cronjob_next_schedule_time{}`
	_, _ = common.CollectAndProcessMetric(query, range5Min, omh.getObjectMetric)
	mh.metric = lastScheduleTime
	query = `kube_cronjob_status_last_schedule_time{}`
	_, _ = common.CollectAndProcessMetric(query, range5Min, omh.getObjectMetric)
	mh.metric = statusActive
	query = `kube_cronjob_status_active{}`
	_, _ = common.CollectAndProcessMetric(query, range5Min, omh.getObjectMetric)
	mh.metric = createTime
	query = `kube_cronjob_created{}`
	_, _ = common.CollectAndProcessMetric(query, range5Min, omh.getObjectMetric)

	// HPA metrics
	common.DebugLogObjectMemStats(common.Hpa)
	var hmhs []*hpaMetricHolder
	var totals int
	for _, th := range hpaTypeHolders {
		hmh := &hpaMetricHolder{objectMetricHolder: &objectMetricHolder{typeHolder: th}}
		query = fmt.Sprintf("%s%s * on (namespace, %[3]s) group_left (%[4]s, %[5]s) (max by (namespace, %[3]s, %[4]s, %[5]s) (%[6]s%[7]s))",
			hmh.query(spec, target, common.Metric), common.Braces, th.getTypeLabelName(),
			strKind, strName, hmh.query(common.InfoSt), common.Braces)
		_, _ = common.CollectAndProcessMetric(query, range5Min, hmh.getHpa)
		query = hmh.query(common.Labels) + common.Braces
		if n, err = common.CollectAndProcessMetric(query, range5Min, hmh.getHpaMetricString); n > 0 {
			hmhs = append(hmhs, hmh)
		}
		if totals += n; totals == common.NumClusters() {
			break
		}
	}

	// current size workloads
	common.DebugLogObjectMemStats(common.CurrentSizeName)
	mh.metric = common.CurrentSizeName
	omh.typeHolder = rsth
	query = `max by (namespace,replicaset) (kube_replicaset_spec_replicas{})`
	_, _ = common.CollectAndProcessMetric(query, range5Min, omh.getObjectMetric)
	const replicaSetSizeByOwner = `max(max by (namespace,replicaset) (kube_replicaset_spec_replicas{}) * on (namespace,replicaset) group_right max by (namespace,replicaset,owner_kind,owner_name) (kube_replicaset_owner%s)) by (namespace,owner_kind,owner_name)`
	omh.typeHolder = dth
	deploymentFallback := common.LabelReplace(fmt.Sprintf(replicaSetSizeByOwner, `{owner_kind="Deployment"}`), common.Deployment, ownerName, common.HasValue)
	query = `max by (namespace,deployment) (kube_deployment_spec_replicas{}) or max by (namespace,deployment) (` + deploymentFallback + ")"
	_, _ = common.CollectAndProcessMetric(query, range5Min, omh.getObjectMetric)
	query = fmt.Sprintf(replicaSetSizeByOwner, `{owner_kind!="Deployment"}`)
	_, _ = common.CollectAndProcessMetric(query, range5Min, omh.getObjectMetricByOwnerKind)
	omh.typeHolder = rcth
	query = `max by (namespace,replicationcontroller) (kube_replicationcontroller_spec_replicas{})`
	_, _ = common.CollectAndProcessMetric(query, range5Min, omh.getObjectMetric)
	_, _ = common.CollectAndProcessMetric(replicationControllerOwnerSizeQuery, range5Min, omh.getObjectMetricByOwnerKind)
	omh.typeHolder = dsth
	query = daemonSetSizeQuery
	_, _ = common.CollectAndProcessMetric(query, range5Min, omh.getObjectMetric)
	omh.typeHolder = ssth
	query = `max by (namespace,statefulset) (kube_statefulset_replicas{})`
	_, _ = common.CollectAndProcessMetric(query, range5Min, omh.getObjectMetric)
	omh.typeHolder = jth
	jczsq := fmt.Sprintf("max by (namespace,job_name) (max_over_time(kube_job_spec_parallelism{}[%dm])) and (max by (namespace,job_name) (max_over_time(kube_job_status_active{}[%dm])) > 0)", common.Params.Collection.SampleRate, common.Params.Collection.SampleRate)
	query = jczsq
	_, _ = common.CollectAndProcessMetric(query, range5Min, omh.getObjectMetric)
	query = fmt.Sprintf("max((%s) * on (namespace,job_name) group_right max(kube_job_owner{}) by (namespace, job_name, owner_kind, owner_name)) by (namespace, owner_kind, owner_name)", jczsq)
	_, _ = common.CollectAndProcessMetric(query, range5Min, omh.getObjectMetricByOwnerKind)

	writeResourceWorkloads()
	containerWorkloadWriters.CloseAndClearWorkloadWriters(common.ContainerEntityKind)

	writeConfig()
	writeAttributes()

	// container workloads
	common.DebugLogObjectMemStats(common.JoinSpace(common.Container, common.Workload))
	groupClauses := buildGroupClauses(common.Metric)
	wq := &workloadQuery{
		hasSuffix:    true,
		aggregators:  map[string]string{common.Max: common.Empty, common.Avg: common.Empty},
		groupClauses: groupClauses,
	}
	getCpuWorkloads(wq)
	getMemoryWorkloads(wq)
	getJvmWorkloads(wq)

	wq.aggregators[common.Max] = common.Empty
	wq.aggregators[common.Avg] = common.Empty

	if common.HasEphemeralStorageExporter(range5Min) {
		wq.metricName = common.CamelCase(common.Ephemeral, common.Storage, common.Usage, common.Bytes)
		wq.aggregatorAsSuffix = true
		rootfsUsage := common.LabelReplace(`ephemeral_storage_container_rootfs_used_bytes{name!~"k8s_POD_.*"}`, common.Container, common.ExportedContainer, common.HasValue)
		logUsage := common.LabelReplace(`ephemeral_storage_container_logs_used_bytes{name!~"k8s_POD_.*"}`, common.Container, common.ExportedContainer, common.HasValue)
		volumeUsage := common.LabelReplace(`ephemeral_storage_container_volume_usage{name!~"k8s_POD_.*"}`, common.Container, common.ExportedContainer, common.HasValue)
		volumeCount := `count by (pod_name, pod_namespace, volume_name) (ephemeral_storage_container_volume_usage{})`
		terminatedFilter := ` * on(pod, namespace) group_left() (max by(pod, namespace) (kube_pod_status_phase{phase="Running"}) == 1)`
		queryTemplate := fmt.Sprintf(`(%[1]s + %[2]s) + on (pod_name, pod_namespace, container) group_left() (sum by (pod_name, pod_namespace, container) (%[3]s * on (pod_name, pod_namespace, volume_name) group_left() (%[4]s == 1)) or sum by (pod_name, pod_namespace, container) (%[2]s * 0)) + on (pod_name, pod_namespace, container) group_left() (sum by (pod_name, pod_namespace, container) (bottomk (1, %[3]s) by (pod_name, pod_namespace, volume_name)  and on (pod_name, pod_namespace, volume_name) (%[4]s > 1)) or sum by (pod_name, pod_namespace, container) (%[2]s * 0))`, rootfsUsage, logUsage, volumeUsage, volumeCount)
		query = common.LabelReplace(common.LabelReplace(queryTemplate, common.Pod, common.PodName, common.Always), common.Namespace, common.PodNamespace, common.Always)
		wq.baseQuery = fmt.Sprintf(`max(%s) by (instance,pod,namespace,container)`, query) + terminatedFilter
		getWorkload(wq)
	}

	// container_fs_usage_bytes is an issue if the k8s cluster container runtime is containerd, see
	// https://github.com/google/cadvisor/issues/2785, https://github.com/google/cadvisor/issues/3315
	// it is supported by docker and cri-o container runtimes
	wq.metricName = common.Disk
	wq.aggregatorAsSuffix = false
	wq.baseQuery = `max(container_fs_usage_bytes{name!~"k8s_POD_.*"}) by (instance,pod,namespace,container)`
	getWorkload(wq)

	wq.metricName = common.CamelCase(common.Cpu, common.Throttling, common.Percent)
	wq.baseQuery = fmt.Sprintf(`(sum by (instance, pod, namespace, container) (increase(container_cpu_cfs_throttled_periods_total{name!~"k8s_POD_.*"}[%dm])) / sum by (instance, pod, namespace, container) (increase(container_cpu_cfs_periods_total{name!~"k8s_POD_.*"}[%dm]) > 0)) * 100`,
		common.Params.Collection.SampleRate, common.Params.Collection.SampleRate)
	getWorkload(wq)

	wq.metricName = common.CamelCase(common.Cpu, common.Throttling, common.Seconds)
	wq.aggregators = map[string]string{common.Sum: common.Empty}
	wq.baseQuery = fmt.Sprintf(`sum(increase(container_cpu_cfs_throttled_seconds_total{name!~"k8s_POD_.*"}[%dm])) by (instance,pod,namespace,container)`,
		common.Params.Collection.SampleRate)
	getWorkload(wq)

	getGpuWorkloads(range5Min, wq, common.Params.Collection.SampleRate)

	wq.metricName = restarts
	wq.hasSuffix = false
	wq.aggregators = map[string]string{common.Sum: common.Empty}
	wq.aggregatorNames = map[string]string{common.Sum: common.Max}
	wq.baseQuery = restartsWorkloadBaseQuery(common.Params.Collection.SampleRate, fstsq)
	getWorkload(wq)

	spmxr := &hpaWorkloadQuery{
		queryContext: spec,
		querySubject: []string{common.Max, common.Replicas},
	}
	spmnr := &hpaWorkloadQuery{
		queryContext: spec,
		querySubject: []string{common.Min, common.Replicas},
	}
	stcr := &hpaWorkloadQuery{
		queryContext: status,
		querySubject: []string{common.Current, common.Replicas},
	}
	hwqs := []*hpaWorkloadQuery{spmxr, spmnr, stcr}

	targetMetricContexts := map[string]string{spec: target, status: common.Current}
	targetMetricQuerySubject := targetMetricSubject[:]
	targetMetricNames := []string{common.Cpu, common.Memory}
	targetMetricTypes := map[string]string{common.Avg: common.Average, common.Utilization: common.Utilization}
	for _, hmh := range hmhs {
		labelFilter := common.Braces
		var hwq *hpaWorkloadQuery
		for _, hwq = range hwqs {
			hwq.getWorkload(hmh, labelFilter)
		}
		hwq = &hpaWorkloadQuery{
			queryContext:       status,
			querySubject:       []string{condition},
			metricNameSuffixes: []string{scaling, limited},
		}
		labelFilter = hpaStatusConditionLabelFilter()
		hwq.getWorkload(hmh, labelFilter)
		for ctx, c := range targetMetricContexts {
			for _, metricName := range targetMetricNames {
				for t, labelType := range targetMetricTypes {
					hwq = &hpaWorkloadQuery{
						queryContext:       ctx,
						querySubject:       targetMetricQuerySubject,
						metricNameSuffixes: []string{metricName, c, t},
					}
					labelFilter = hpaTargetMetricLabelFilter(metricName, labelType)
					hwq.getWorkload(hmh, labelFilter)
				}
			}
		}
	}
}

func getCpuWorkloads(wq *workloadQuery) {
	getAvgMaxSeparateQueries(wq, cpuQueryMap())
}

func cpuQueryMap() map[string][]*baseWorkloadQuery {
	mNameElements := []string{custom, common.Cpu, common.MCoresSt}
	metrics := map[string]string{
		common.CamelCase(mNameElements[1:]...): "container_cpu_usage_seconds_total",
		common.CamelCase(mNameElements...):     "custom_container_cpu_sizing_seconds_total",
	}
	var maxBaseWqw, avgBaseWqw []*baseWorkloadQuery
	for mName, metric := range metrics {
		maxBaseWqw = append(maxBaseWqw, &baseWorkloadQuery{
			metricName: mName,
			baseQuery:  fmt.Sprintf(`%s(round(1000 * irate(%s{name!~"k8s_POD_.*"}[*3]), 1)[%dm:*1])`, common.AggOverTime(common.Max), metric, common.Params.Collection.SampleRate),
		})
		avgBaseWqw = append(avgBaseWqw, &baseWorkloadQuery{
			metricName: mName,
			baseQuery:  fmt.Sprintf(`1000 * rate(%s{name!~"k8s_POD_.*"}[%dm])`, metric, common.Params.Collection.SampleRate),
		})
	}
	return map[string][]*baseWorkloadQuery{
		common.Max: maxBaseWqw,
		common.Avg: avgBaseWqw,
	}
}

func getMemoryWorkloads(wq *workloadQuery) {
	getAvgMaxSeparateQueries(wq, memQueryMap())
}

func addToQueryMap(queryMap map[string][]*baseWorkloadQuery, mName, agg, metric, suffix string, scrapeMultiplier int) {
	baseQuery := common.AggOverTimeQuerySubQueries(metric, agg, common.Step, scrapeMultiplier)
	queryMap[agg] = append(queryMap[agg], &baseWorkloadQuery{
		metricName: mName,
		baseQuery:  baseQuery,
		aggSuffix:  suffix,
	})
}

func memQueryMap() map[string][]*baseWorkloadQuery {
	queryMap := make(map[string][]*baseWorkloadQuery)
	suffixes := map[string]string{
		common.Avg: " / (1024 * 1024)",
		common.Max: common.Empty,
	}
	metrics := map[string]string{
		common.Mem:                              `container_memory_usage_bytes{name!~"k8s_POD_.*"}`,
		rss:                                     `container_memory_rss{name!~"k8s_POD_.*"}`,
		common.WorkingSet:                       `container_memory_working_set_bytes{name!~"k8s_POD_.*"}`,
		common.CamelCase(custom, common.Memory): `custom_container_memory_sizing_bytes{name!~"k8s_POD_.*"}`,
	}
	for _, agg := range aggregators {
		for mName, metric := range metrics {
			addToQueryMap(queryMap, mName, agg, metric, suffixes[agg], common.UnknownValue)
		}
	}
	return queryMap
}

func getAvgMaxSeparateQueries(wq *workloadQuery, queryMap map[string][]*baseWorkloadQuery) {
	for agg, baseQueries := range queryMap {
		for _, baseQuery := range baseQueries {
			wq.metricName = baseQuery.metricName
			wq.baseQuery = baseQuery.baseQuery
			wq.aggregators = map[string]string{agg: baseQuery.aggSuffix}
			getWorkload(wq)
		}
	}
}

type gpuWorkloadQuery struct {
	metricName       string
	baseQuery        map[string]string
	appendToPrevious bool
	queryFunc        map[string]func(string) string
	useSubquery      map[string]bool
}

func makeGpuWorkloadQueries(sampleRate uint64) []*gpuWorkloadQuery {
	dcgmMemoryUsed := dcgmContainerMetric("DCGM_FI_DEV_FB_USED{}", common.Sum)
	dcgmMemoryTotal := dcgmContainerMetric("DCGM_FI_DEV_FB_USED{} + DCGM_FI_DEV_FB_FREE{}", common.Sum)
	const podContainer = "namespace,pod,container"
	return []*gpuWorkloadQuery{
		{
			metricName: common.CamelCase(common.Gpu, common.Utilization),
			baseQuery: map[string]string{
				common.Dcgm:     dcgmContainerMetric("DCGM_FI_DEV_GPU_UTIL{} <= 100", common.Avg),
				common.KubexGpu: makeKubexGpuQuery("kubex_gpu_container_sm_utilization_percent_seconds_total", common.Avg, sampleRate),
			},
			useSubquery: map[string]bool{
				common.Dcgm:     true,
				common.KubexGpu: true,
			},
		},
		{
			metricName: common.CamelCase(common.Gpu, common.Utilization, common.Gpus),
			baseQuery: map[string]string{
				common.Dcgm:     ` * on (` + podContainer + `) max by (` + podContainer + `) (kube_pod_container_resource_requests{resource="` + common.NvidiaGpuResource + `"}) / 100`,
				common.KubexGpu: ` * on (` + podContainer + `) max by (` + podContainer + `) (` + common.ExportedLabelsReplace("kubex_gpu_container_requests{}") + `) / 100`,
			},
			appendToPrevious: true,
			useSubquery: map[string]bool{
				common.KubexGpu: true,
			},
		},
		{
			metricName: common.CamelCase(common.Gpu, common.Mem, common.Utilization),
			baseQuery: map[string]string{
				common.Dcgm:     "(100 * " + dcgmMemoryUsed + " / (" + dcgmMemoryTotal + " > 0))",
				common.KubexGpu: makeKubexGpuQuery("kubex_gpu_container_memory_footprint_percent", common.Avg, 0),
			},
			useSubquery: map[string]bool{
				common.Dcgm:     true,
				common.KubexGpu: true,
			},
		},
		{
			metricName: common.CamelCase(common.Gpu, common.Mem, common.Used),
			baseQuery: map[string]string{
				common.Dcgm:     dcgmMemoryUsed,
				common.KubexGpu: makeKubexGpuQuery("kubex_gpu_container_memory_bytes", common.Sum, 0),
			},
			queryFunc: map[string]func(string) string{
				common.KubexGpu: toMib,
			},
			useSubquery: map[string]bool{
				common.Dcgm:     true,
				common.KubexGpu: true,
			},
		},
		{
			metricName: common.CamelCase(common.Gpu, common.Power, common.Usage),
			baseQuery: map[string]string{
				common.Dcgm: dcgmContainerMetric("DCGM_FI_DEV_POWER_USAGE{}", common.Sum),
				// cannot map the power usage to a specific process
			},
			useSubquery: map[string]bool{common.Dcgm: true},
		},
	}
}

func dcgmContainerMetric(query, aggregation string) string {
	return aggregation + " by (namespace,pod,container) (max by (namespace,pod,container,UUID,gpu,GPU_I_ID) (" +
		common.ExportedLabelsReplace(query) + "))"
}

func makeKubexGpuQuery(metric string, agg string, sampleRate uint64, extraLabels ...string) string {
	fn := fmt.Sprintf("%s%s", metric, common.Braces)
	if sampleRate > 0 {
		fn = fmt.Sprintf("rate(%s[%dm])", fn, sampleRate)
	}
	fn = common.ExportedLabelsReplace(fn)
	labels := []string{common.Namespace, common.Pod, common.Container}
	labels = append(labels, extraLabels...)
	byExc := strings.Join(labels, common.Comma)
	byInc := strings.Join([]string{byExc, containerIdLabel}, common.Comma)
	return fmt.Sprintf("max by (%s) (%s by (%s) (%s))", byExc, agg, byInc, fn)
}

var aggregators = []string{common.Avg, common.Max}

func toMib(q string) string {
	return fmt.Sprintf("(%s / %d)", q, common.Mib)
}

const gpuExporterExclusionName = "exclude-by-gpu-exporter"

func getGpuWorkloads(range5Min *v1.Range, wq *workloadQuery, sampleRate uint64) {
	exporters := common.ActiveGpuExporters(range5Min)
	if len(exporters) == 0 {
		return
	}
	gqg := common.GpuQueryGenerator{}
	gpuWorkloadQueries := makeGpuWorkloadQueries(sampleRate)
	wq.aggregatorAsSuffix = true
	defer func() {
		wq.aggregatorAsSuffix = false
		common.UnregisterClusterQueryExclusion(gpuExporterExclusionName)
	}()
	for _, ge := range exporters {
		activeExporter := ge
		common.RegisterClusterQueryExclusion(gpuExporterExclusionName, func(cluster, _ string) bool {
			return cluster != common.Empty && common.GetGpuExporterType(range5Min, cluster) != activeExporter
		})
		for _, agg := range aggregators {
			for _, gwq := range gpuWorkloadQueries {
				baseQuery := gwq.baseQuery[ge]
				if baseQuery == common.Empty {
					continue
				}
				wq.metricName = gwq.metricName
				if gwq.appendToPrevious {
					wq.baseQuery += baseQuery
				} else {
					gqg.F = gwq.queryFunc[ge]
					gqg.UseSubquery = gwq.useSubquery[ge]
					wq.baseQuery = gqg.GpuAggOverTimeQuery(baseQuery, agg)
				}
				wq.aggregators = map[string]string{agg: common.Empty}
				getWorkload(wq)
			}
		}
	}
}

const (
	unownedGroupClause               = ` * on (namespace,pod) group_left max(%s) by (namespace,pod,container)`
	directlyOwnedGroupClause         = ` * on (namespace,pod) group_left (owner_kind,owner_name) max(kube_pod_owner{}) by (namespace,owner_kind,owner_name,pod)`
	replicaSetGroupClause            = ` * on (namespace,pod) group_left (replicaset) max(label_replace(kube_pod_owner{owner_kind="ReplicaSet"}, "replicaset", "$1", "owner_name", "(.*)")) by (namespace,replicaset,pod) * on (namespace,replicaset) group_left (owner_kind,owner_name) max(kube_replicaset_owner{}) by (namespace,owner_kind,owner_name,replicaset)`
	jobGroupClause                   = ` * on (namespace,pod) group_left (job) max(label_replace(kube_pod_owner{owner_kind="Job"}, "job", "$1", "owner_name", "(.*)")) by (namespace,job,pod) * on (namespace,job) group_left (owner_kind,owner_name) max(label_replace(kube_job_owner{}, "job", "$1", "job_name", "(.*)")) by (namespace,owner_kind,owner_name,job)`
	replicationControllerGroupClause = ` * on (namespace,pod) group_left (replicationcontroller) max(label_replace(kube_pod_owner{owner_kind="ReplicationController",owner_is_controller="true"}, "replicationcontroller", "$1", "owner_name", "(.*)")) by (namespace,replicationcontroller,pod) * on (namespace,replicationcontroller) group_left (owner_kind,owner_name) max(` + replicationControllerOwnerSelector + `) by (namespace,owner_kind,owner_name,replicationcontroller)`
)

func buildGroupClauses(subject string) map[string]*queryProcessorBuilder {
	useSuffix := subject == common.Metric
	groupClauses := make(map[string]*queryProcessorBuilder, 5)
	buildGroupClause(groupClauses, false, unownedGroupClause, useSuffix)
	buildGroupClause(groupClauses, true, directlyOwnedGroupClause, useSuffix)
	if len(detectedOwnershipTypes[common.ReplicaSet]) > 0 {
		buildGroupClause(groupClauses, true, replicaSetGroupClause, useSuffix)
	}
	if len(detectedOwnershipTypes[common.Job]) > 0 {
		buildGroupClause(groupClauses, true, jobGroupClause, useSuffix)
	}
	for _, owners := range detectedOwnershipTypes[common.ReplicationController] {
		if len(owners) > 0 {
			buildGroupClause(groupClauses, true, replicationControllerGroupClause, useSuffix)
			break
		}
	}
	return groupClauses
}

type groupClauseBuilder struct {
	suffix string
	args   []any
}

func buildGroupClause(qpbs map[string]*queryProcessorBuilder, owned bool, clauseFormat string, useSuffix bool) {
	ensureGroupClauseBuilders()
	gcb := groupClauseBuilders[owned]
	clf := clauseFormat
	if useSuffix {
		clf += gcb.suffix
	}
	cl := fmt.Sprintf(clf, gcb.args...)
	var lnt labelNamesType
	var th *typeHolder
	if owned {
		lnt = fullOwnerLabelNames
		th = &typeHolder{}
	} else {
		lnt = podLabelNames
		th = pth
	}
	qpbs[cl] = &queryProcessorBuilder{lnt: lnt, th: th}
}

var groupClauseBuilders map[bool]*groupClauseBuilder

var gcbOnce sync.Once

func ensureGroupClauseBuilders() {
	gcbOnce.Do(func() {
		groupClauseBuilders = map[bool]*groupClauseBuilder{
			true:  {suffix: `) by (namespace,owner_kind,owner_name,container)`},
			false: {suffix: `) by (namespace,pod,container)`, args: []any{getOwnerQuery("kube_pod_owner", false)}},
		}
	})
}
