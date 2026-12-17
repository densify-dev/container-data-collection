package common

import (
	"fmt"
	"io"
	"math"
	"os"
	"strings"

	v1 "github.com/prometheus/client_golang/api/prometheus/v1"
	"github.com/prometheus/common/model"
)

type NameType uint

const (
	MetricName NameType = iota
	FileName
)

type WorkloadMetricHolder struct {
	fileName, metricName string
}

func NewWorkloadMetricHolder(nameElements ...string) *WorkloadMetricHolder {
	name := JoinSpace(nameElements...)
	return &WorkloadMetricHolder{
		fileName:   snakeCase(name),
		metricName: camelCase(name),
	}
}

func (wmh *WorkloadMetricHolder) OverrideFileName(nameElements ...string) *WorkloadMetricHolder {
	wmh.fileName = SnakeCase(nameElements...)
	return wmh
}

func (wmh *WorkloadMetricHolder) GetMetricName() string {
	return wmh.metricName
}

func (wmh *WorkloadMetricHolder) GetFileName() string {
	return wmh.fileName
}

func (wmh *WorkloadMetricHolder) GetName(nt NameType, singular bool) (name string) {
	switch nt {
	case MetricName:
		name = wmh.GetMetricName()
	case FileName:
		name = wmh.GetFileName()
	}
	if singular {
		name = Singular(name)
	}
	return
}

func (wmh *WorkloadMetricHolder) GetWorkload(query string, metricField []model.LabelName, entityKind string) {
	wmh.GetWorkloadFieldsFunc(query, metricField, nil, entityKind)
}

// GetWorkloadFieldsFunc - call this function directly ONLY if you need to provide the FieldsFunc;
// otherwise use GetWorkload
func (wmh *WorkloadMetricHolder) GetWorkloadFieldsFunc(query string, metricField []model.LabelName, ff FieldsFunc, entityKind string) {
	callDepth := 2
	if ff == nil {
		callDepth++
	}
	GetWorkload(callDepth, wmh.fileName, wmh.metricName, query, metricField, ff, entityKind, Metric, nil)
}

func (wmh *WorkloadMetricHolder) GetWorkloadQueryVariants(callDepth int, qps map[string]*QueryProcessor, entityKind string) {
	GetWorkloadQueryVariantsFieldConversion(callDepth+1, wmh.fileName, wmh.metricName, qps, entityKind, Metric, nil)
}

// common WorkloadMetricHolder structs
var (
	CpuUtilization                     = NewWorkloadMetricHolder(Cpu, Utilization)
	MemoryBytes                        = NewWorkloadMetricHolder(Memory, Bytes).OverrideFileName(Memory, Raw, Bytes)
	MemoryActualWorkload               = NewWorkloadMetricHolder(Memory, Actual, Workload)
	MemoryWs                           = NewWorkloadMetricHolder(Memory, WorkingSet)
	MemoryUtilization                  = NewWorkloadMetricHolder(Memory, Utilization)
	MemoryActualUtilization            = NewWorkloadMetricHolder(Memory, Actual, Utilization)
	MemoryWsUtilization                = NewWorkloadMetricHolder(Memory, WorkingSet, Utilization)
	GpuUtilizationAvg                  = NewWorkloadMetricHolder(Gpu, Utilization, Avg)
	GpuUtilizationMax                  = NewWorkloadMetricHolder(Gpu, Utilization, Max)
	GpuUtilizationGpusAvg              = NewWorkloadMetricHolder(Gpu, Utilization, Gpus, Avg)
	GpuUtilizationGpusMax              = NewWorkloadMetricHolder(Gpu, Utilization, Gpus, Max)
	GpuMemUtilizationAvg               = NewWorkloadMetricHolder(Gpu, Mem, Utilization, Avg)
	GpuMemUtilizationMax               = NewWorkloadMetricHolder(Gpu, Mem, Utilization, Max)
	GpuMemUsedAvg                      = NewWorkloadMetricHolder(Gpu, Mem, Used, Avg)
	GpuMemUsedMax                      = NewWorkloadMetricHolder(Gpu, Mem, Used, Max)
	GpuPowerUsageAvg                   = NewWorkloadMetricHolder(Gpu, Power, Usage, Avg)
	GpuPowerUsageMax                   = NewWorkloadMetricHolder(Gpu, Power, Usage, Max)
	DiskReadBytes                      = NewWorkloadMetricHolder(Disk, Read, Bytes)
	DiskWriteBytes                     = NewWorkloadMetricHolder(Disk, Write, Bytes)
	DiskTotalBytes                     = NewWorkloadMetricHolder(Disk, Total, Bytes)
	DiskReadOps                        = NewWorkloadMetricHolder(Disk, Read, Ops)
	DiskWriteOps                       = NewWorkloadMetricHolder(Disk, Write, Ops)
	DiskTotalOps                       = NewWorkloadMetricHolder(Disk, Total, Ops)
	NetReceivedBytes                   = NewWorkloadMetricHolder(Net, Received, Bytes)
	NetSentBytes                       = NewWorkloadMetricHolder(Net, Sent, Bytes)
	NetTotalBytes                      = NewWorkloadMetricHolder(Net, Total, Bytes)
	NetReceivedPackets                 = NewWorkloadMetricHolder(Net, Received, Packets)
	NetSentPackets                     = NewWorkloadMetricHolder(Net, Sent, Packets)
	NetTotalPackets                    = NewWorkloadMetricHolder(Net, Total, Packets)
	CurrentSize                        = NewWorkloadMetricHolder(Current, Size)
	CpuLimits                          = NewWorkloadMetricHolder(Cpu, Limits)
	CpuRequests                        = NewWorkloadMetricHolder(Cpu, Requests)
	MemoryLimits                       = NewWorkloadMetricHolder(Memory, Limits)
	MemoryRequests                     = NewWorkloadMetricHolder(Memory, Requests)
	MemLimits                          = NewWorkloadMetricHolder(Mem, Limits)
	MemRequests                        = NewWorkloadMetricHolder(Mem, Requests)
	GpuLimits                          = NewWorkloadMetricHolder(Gpu, Limits)
	GpuRequests                        = NewWorkloadMetricHolder(Gpu, Requests)
	PodsLimits                         = NewWorkloadMetricHolder(Pods, Limits).OverrideFileName(Pods)
	CpuReservationPercent              = NewWorkloadMetricHolder(Cpu, Reservation, Percent)
	MemoryReservationPercent           = NewWorkloadMetricHolder(Memory, Reservation, Percent)
	GpuReservationPercent              = NewWorkloadMetricHolder(Gpu, Reservation, Percent)
	PodCount                           = NewWorkloadMetricHolder(Pod, Count)
	OomKillEvents                      = NewWorkloadMetricHolder(Oom, Kill, Events)
	CpuThrottlingEvents                = NewWorkloadMetricHolder(Cpu, Throttling, Events)
	EphemeralStorageRequests           = NewWorkloadMetricHolder(Ephemeral, Storage, Requests)
	EphemeralStorageLimits             = NewWorkloadMetricHolder(Ephemeral, Storage, Limits)
	EphemeralStorageReservationPercent = NewWorkloadMetricHolder(Ephemeral, Storage, Reservation, Percent)
	EphemeralStorageUsageBytes         = NewWorkloadMetricHolder(Ephemeral, Storage, Usage, Bytes)
	EphemeralStorageUsageUtilization   = NewWorkloadMetricHolder(Ephemeral, Storage, Usage, Utilization)
)

const networkDevicePattern = `lo|veth.*|docker.*|cilium.*|lxc.*|cali.*|flannel.*|cni[0-9]+|cbr[0-9]+|tunl0|vxlan(?:-v6)?[.]calico.*|wireguard[.]cali.*|wg-v6[.]cali.*|kube-ipvs0|eni[0-9a-f]{11}|azv.*|br-int|br-ex|breth0|ovn-k8s-mp0|genev_sys_.*|ovs-system|[0-9a-f]{15}|gke[0-9a-f]+|.+[.][0-9]+`

// NetworkDeviceSelector excludes loopback and common internal virtual links, not CNI-managed uplinks or bonds.
const NetworkDeviceSelector = `{device!~"` + networkDevicePattern + `"}`

// NetworkTrafficDeviceSelector also excludes bonded/teamed master interfaces so traffic is not double-counted with member NICs.
const NetworkTrafficDeviceSelector = `{device!~"` + networkDevicePattern + `|bond[0-9]+|team[0-9]+"}`

func NetworkWorkloadQueries(label model.LabelName) map[*WorkloadMetricHolder]string {
	window := "[" + Params.Collection.SampleRateSt + "m])"
	selector := strings.TrimSuffix(NetworkTrafficDeviceSelector, rightBrace) + fmt.Sprintf(`,%s!=""}`, label)
	dedup := func(metric string) string {
		return fmt.Sprintf("max by (%s, device) (irate(%s%s%s)", label, metric, selector, window)
	}
	receivedBytes := dedup("node_network_receive_bytes_total")
	sentBytes := dedup("node_network_transmit_bytes_total")
	receivedPackets := dedup("node_network_receive_packets_total")
	sentPackets := dedup("node_network_transmit_packets_total")
	return map[*WorkloadMetricHolder]string{
		NetReceivedBytes:   receivedBytes,
		NetSentBytes:       sentBytes,
		NetTotalBytes:      sentBytes + " + " + receivedBytes,
		NetReceivedPackets: receivedPackets,
		NetSentPackets:     sentPackets,
		NetTotalPackets:    sentPackets + " + " + receivedPackets,
	}
}

func DiskWorkloadQueries(label model.LabelName) map[*WorkloadMetricHolder]string {
	window := "[" + Params.Collection.SampleRateSt + "m])"
	selector := fmt.Sprintf(`{device!~"dm-.*",%s!=""}`, label)
	dedup := func(metric string) string {
		return fmt.Sprintf("max by (%s, device) (irate(%s%s%s)", label, metric, selector, window)
	}
	readBytes := dedup("node_disk_read_bytes_total")
	writeBytes := dedup("node_disk_written_bytes_total")
	readOps := dedup("node_disk_reads_completed_total")
	writeOps := dedup("node_disk_writes_completed_total")
	return map[*WorkloadMetricHolder]string{
		DiskReadBytes:  readBytes,
		DiskWriteBytes: writeBytes,
		DiskTotalBytes: readBytes + " + " + writeBytes,
		DiskReadOps:    readOps,
		DiskWriteOps:   writeOps,
		DiskTotalOps:   readOps + " + " + writeOps,
	}
}

// FilterTerminatedContainers returns deduplicated, non-terminated containers in
// Running pods. Pass an empty initContainers selector for legacy metrics that
// do not include init containers. Resource selectors apply only to input metrics.
func FilterTerminatedContainers(containers, initContainers string) string {
	query := "(" + containers + " unless on (namespace, pod, uid, container) ((kube_pod_container_status_terminated{} or kube_pod_container_status_terminated_reason{}) == 1))"
	if initContainers != Empty {
		query += " or ((" + initContainers + ` and on (namespace, pod, uid, container) (kube_pod_init_container_info{restart_policy="Always"} == 1)) unless on (namespace, pod, uid, container) ((kube_pod_init_container_status_terminated{} or kube_pod_init_container_status_terminated_reason{}) == 1))`
	}
	return "max by (node, namespace, pod, uid, container, resource) ((" + query + `) and on (namespace, pod, uid) (kube_pod_status_phase{phase="Running"} == 1))`
}

func QueryForResource(query, resource string) string {
	return strings.ReplaceAll(query, Braces, fmt.Sprintf(`{%s="%s"}`, Resource, resource))
}

func nodeRequestsQuery(resource, suffix string) string {
	var query string
	switch resource {
	case Cpu, Memory, NvidiaGpuResource:
		query = FilterTerminatedContainers(QueryForResource("kube_pod_container_resource_requests{}", resource), QueryForResource("kube_pod_init_container_resource_requests{}", resource))
	default:
		query = FilterTerminatedContainers(fmt.Sprintf("kube_pod_container_resource_requests_%s{}", resource), Empty)
	}
	return "sum(sum(" + query + suffix + ") by (node)%s)"
}

func nodeReservationPercentQuery(resource string) string {
	var allocatable string
	switch resource {
	case Cpu, Memory, NvidiaGpuResource:
		allocatable = QueryForResource("kube_node_status_allocatable{}", resource)
	default:
		allocatable = "kube_node_status_allocatable_" + resource + "{}"
	}
	return "100 * " + nodeRequestsQuery(resource, Empty) + " / sum(max(" + allocatable + ") by (node)%s)"
}

func nodeConditionalQueries(resource, suffix string) []string {
	return []string{
		nodeRequestsQuery(resource, suffix),
		nodeReservationPercentQuery(resource),
	}
}

var conditionalQueries = makeConditionalQueries()

const (
	toMiB = "/1024/1024"
)

func makeConditionalQueries() map[bool][]string {
	m := make(map[bool][]string, 2)
	m[true] = append(m[true], nodeConditionalQueries(Cpu, Empty)...)
	m[true] = append(m[true], nodeConditionalQueries(Memory, toMiB)...)
	m[true] = append(m[true], nodeConditionalQueries(NvidiaGpuResource, Empty)...)
	m[false] = append(m[false], nodeConditionalQueries(SnakeCase(Cpu, "cores"), Empty)...)
	m[false] = append(m[false], nodeConditionalQueries(SnakeCase(Memory, "bytes"), toMiB)...)
	m[false] = append(m[false], Empty, Empty) // No queries for GpuRequests and GpuReservationPercent
	return m
}

var conditionalMetricHolders = []*WorkloadMetricHolder{
	CpuRequests,
	CpuReservationPercent,
	MemoryRequests,
	MemoryReservationPercent,
	GpuRequests,
	GpuReservationPercent,
}

func GetConditionalMetricsWorkload(indicators map[string]int, indicator string, querySubToMetricFields map[string][]model.LabelName, entityKind string, subject string, fieldsFunc func([]model.LabelName) FieldsFunc) {
	for _, f := range FoundIndicatorCounter(indicators, indicator) {
		for i, q := range conditionalQueries[f] {
			if q == Empty {
				continue
			}
			// substitute querySub in query and recreate queryToMetricFields map
			qps := make(map[string]*QueryProcessor, len(querySubToMetricFields))
			n := strings.Count(q, "%s")
			for querySub, metricFields := range querySubToMetricFields {
				querySubs := make([]any, n)
				qs, comment := SplitQuery(querySub)
				for j := 0; j < n; j++ {
					querySubs[j] = qs
				}
				query := fmt.Sprintf(q, querySubs...) + comment
				processor := &QueryProcessor{MetricFields: metricFields}
				if fieldsFunc != nil {
					processor.FF = fieldsFunc(metricFields)
				}
				qps[query] = processor
			}
			cmh := conditionalMetricHolders[i]
			GetWorkloadQueryVariants(2, cmh.fileName, cmh.metricName, qps, entityKind, subject, nil)
		}
	}
}

type QueryProcessor struct {
	MetricFields []model.LabelName
	FF           FieldsFunc
}

// GetWorkload used to query for the workload data and then calls write workload
func GetWorkload(callDepth int, fileName, metricName, query string, metricFields []model.LabelName, ff FieldsFunc, entityKind string, subject string, tvp QueryProvider) {
	qps := map[string]*QueryProcessor{query: {MetricFields: metricFields, FF: ff}}
	GetWorkloadQueryVariants(callDepth+1, fileName, metricName, qps, entityKind, subject, tvp)
}

func GetWorkloadQueryVariants(callDepth int, fileName, metricName string, queryProcessors map[string]*QueryProcessor, entityKind string, subject string, tvp QueryProvider) {
	GetWorkloadQueryVariantsFieldConversion(callDepth+1, fileName, metricName, queryProcessors, entityKind, subject, tvp)
}

func GetWorkloadQueryVariantsFieldConversion(callDepth int, fileName, metricName string, queryProcessors map[string]*QueryProcessor, entityKind string, subject string, qp QueryProvider) {
	prov := queryProviderOrDefault(qp)
	csvHeaderFormat, f := GetCsvHeaderFormat(entityKind, subject)
	if !f {
		LogError(fmt.Errorf("no CSV header format found"), EntityFormat)
		return
	}
	clusterFiles := make(map[string]*os.File)
	rng := prov.CalculateRange()
	for query, processor := range queryProcessors {
		results, _, err := CollectMetric(callDepth+1, query, rng)
		for cluster, result := range results {
			if result == nil || result.Error == errNoData {
				delete(results, cluster)
			}
		}
		ProcessResultsWithMetric(callDepth, metricName, results, err, query, func(cluster string, result model.Matrix) {
			if result.Len() == 0 {
				return
			}
			getFile := func() *os.File {
				file, initialized := clusterFiles[cluster]
				if !initialized {
					file = InitWorkloadFile(cluster, fileName, entityKind, csvHeaderFormat, metricName)
					clusterFiles[cluster] = file
				}
				return file
			}
			fp := &FieldProvider{Cluster: cluster, MetricFields: processor.MetricFields, ConvF: processor.FF, QProv: prov}
			if err := writeWorkload(getFile, cluster, result, fp); err != nil {
				LogError(err, ClusterFileFormat, cluster, fileName)
			}
		})
	}
	// close the workload files
	for cluster, file := range clusterFiles {
		if file != nil {
			if err := file.Close(); err != nil {
				LogError(err, ClusterFileFormat, cluster, fileName)
			}
		}
	}
}

func InitWorkloadFile(cluster, fileName, entityKind, csvHeaderFormat, metricName string) *os.File {
	path := GetFileName(cluster, entityKind, fileName)
	var err error
	if _, err = os.Stat(path); err == nil {
		err = fmt.Errorf("%s %v", path, os.ErrExist)
		LogError(err, DefaultLogFormat, cluster, entityKind)
		return nil
	}
	var workloadWrite *os.File
	if workloadWrite, err = os.Create(path); err != nil {
		LogError(err, DefaultLogFormat, cluster, entityKind)
		return nil
	}
	_, err = fmt.Fprintf(workloadWrite, csvHeaderFormat, metricName)
	if err != nil {
		LogError(err, DefaultLogFormat, cluster, entityKind)
		_ = workloadWrite.Close()
		return nil
	}
	return workloadWrite
}

func hasValidValue(values []model.SamplePair) bool {
	for i := range values {
		if IsValidValue(&values[i]) {
			return true
		}
	}
	return false
}

func writeWorkload(getFile func() *os.File, clusterName string, result model.Matrix, fp *FieldProvider) error {
	for _, ss := range result {
		if !hasValidValue(ss.Values) {
			continue
		}
		if f, ok := fp.Fields(ss.Metric); ok {
			file := getFile()
			if file == nil {
				return nil
			}
			if err := WriteValues(file, clusterName, f, ss.Values, fp.QProv); err != nil {
				return err
			}
		}
	}
	return nil
}

type FieldsFunc func(string, []string) ([]string, bool)

type FieldProvider struct {
	Cluster      string
	MetricFields []model.LabelName
	ConvF        FieldsFunc
	QProv        QueryProvider
}

func (fp *FieldProvider) Fields(metric model.Metric) (string, bool) {
	var f string
	var fields []string
	ok := true
	for _, mf := range fp.MetricFields {
		var field model.LabelValue
		if field, ok = metric[mf]; ok {
			fields = append(fields, string(field))
		} else {
			break
		}
	}
	if ok && fp.ConvF != nil {
		fields, ok = fp.ConvF(fp.Cluster, fields)
	}
	if ok {
		f = JoinComma(fields...)
	}
	return f, ok
}

func WriteValues(file io.Writer, clusterName, fields string, values []model.SamplePair, qp QueryProvider) error {
	for _, value := range values {
		if !IsValidValue(&value) {
			continue
		}
		prov := queryProviderOrDefault(qp)
		if tv := prov.TimeAndValues(&value); tv != nil {
			for i := 0; i < tv.Count; i++ {
				var err error
				if _, err = fmt.Fprintf(file, "%s,", clusterName); err != nil {
					return err
				}
				if fields != Empty {
					if _, err = fmt.Fprintf(file, "%s,", ReplaceSemiColons(fields)); err != nil {
						return err
					}
				}
				if _, err = fmt.Fprintf(file, "%s,%s\n", FormatTime(tv.Time), tv.Values); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

type TimeAndValues struct {
	Time   model.Time
	Values string
	Count  int
}

type QueryProvider interface {
	TimeAndValues(value *model.SamplePair) *TimeAndValues
	CalculateRange() *v1.Range
}

func IsValidValue(value *model.SamplePair) bool {
	f := float64(value.Value)
	return !math.IsNaN(f) && !math.IsInf(f, 0)
}

type MetricTimeAndValuesProvider struct {
}

func (mtvp *MetricTimeAndValuesProvider) TimeAndValues(value *model.SamplePair) *TimeAndValues {
	return &TimeAndValues{
		Time:   value.Timestamp,
		Values: fmt.Sprintf("%f", value.Value),
		Count:  1,
	}
}

func (mtvp *MetricTimeAndValuesProvider) CalculateRange() *v1.Range {
	return TimeRange()
}

var metricTimeAndValuesProvider = &MetricTimeAndValuesProvider{}

func queryProviderOrDefault(qp QueryProvider) QueryProvider {
	if qp == nil {
		return metricTimeAndValuesProvider
	} else {
		return qp
	}
}

type ClusterWorkloadWriters map[string]*os.File
type WorkloadWriters map[string]ClusterWorkloadWriters

func NewWorkloadWriters() WorkloadWriters {
	return make(WorkloadWriters)
}

func (wws WorkloadWriters) AddMetricWorkloadWriters(wmhs ...*WorkloadMetricHolder) {
	for _, wmh := range wmhs {
		metric := wmh.GetName(MetricName, true)
		wws[metric] = make(ClusterWorkloadWriters)
	}
}

func (wws WorkloadWriters) CloseAndClearWorkloadWriters(entityKind string) {
	for _, cws := range wws {
		for cluster, file := range cws {
			if err := file.Close(); err != nil {
				LogError(err, DefaultLogFormat, cluster, entityKind)
			}
		}
		clear(cws)
	}
	clear(wws)
}

type WorkloadProducer interface {
	GetCluster() string
	GetEntityKind() string
	GetRowPrefixes() []string
	ShouldWrite(metric string) bool
}

func WriteWorkload(wp WorkloadProducer, wws WorkloadWriters, wmh *WorkloadMetricHolder, ss *model.SampleStream, f ConvFunc[float64]) {
	metric := wmh.GetName(MetricName, true)
	if !wp.ShouldWrite(metric) {
		return
	}
	cluster := wp.GetCluster()
	ek := wp.GetEntityKind()
	var file *os.File
	var err error
	if file = wws[metric][cluster]; file == nil {
		if file, err = os.Create(GetFileName(cluster, ek, wmh.GetName(FileName, true))); err == nil {
			hf, _ := GetCsvHeaderFormat(ek, Metric)
			if _, err = fmt.Fprintf(file, hf, metric); err == nil {
				wws[metric][cluster] = file
			} else {
				LogError(err, DefaultLogFormat, cluster, ek)
				_ = file.Close()
			}
		} else {
			LogError(err, DefaultLogFormat, cluster, ek)
		}
	}
	if err == nil && file != nil {
		vals := make([]float64, len(ss.Values))
		times := make([]string, len(ss.Values))
		for i, value := range ss.Values {
			val := float64(value.Value)
			if f != nil {
				val = f(val)
			}
			vals[i] = val
			times[i] = FormatTime(value.Timestamp)
		}
	outer:
		for _, rowPrefix := range wp.GetRowPrefixes() {
			for i, t := range times {
				if _, err = fmt.Fprintf(file, "%s,%s,%f\n", rowPrefix, t, vals[i]); err != nil {
					LogError(err, DefaultLogFormat, cluster, ek)
					break outer
				}
			}
		}
	}
}
