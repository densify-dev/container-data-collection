package common

import (
	"fmt"
	"strings"
	"time"
)

type QueryAdjuster func(string) string

const (
	labelsPlaceholderBraces = leftBrace + labelsPlaceholder + rightBrace
	commaLabelsPlaceholder  = Comma + labelsPlaceholder
	CommentCharacter        = "#"
	ClusterCommentFmt       = Space + CommentCharacter + Space + ClusterFormat
)

type clusterLabelsEmbedder interface {
	embedClusterLabels(query string) (string, error)
}

type queryType int

const (
	plain queryType = iota
	aggregator
	labeled
)

var cles = make(map[queryType]map[int]clusterLabelsEmbedder)

func createRange(n int) (r []int) {
	r = make([]int, n)
	for i := range r {
		r[i] = i
	}
	return
}

func getClusterLabelsEmbedder(query string) (cle clusterLabelsEmbedder) {
	var qt queryType
	var n int
	if k := len(selectorEnds(query)); k > 0 {
		qt, n = labeled, k
	} else if strings.Contains(query, RightBracket) {
		qt, n = aggregator, 1
	} else {
		qt = plain
	}
	return getLabelsEmbedder(qt, n)
}

func getLabelsEmbedder(qt queryType, n int) clusterLabelsEmbedder {
	var m map[int]clusterLabelsEmbedder
	var f bool
	if m, f = cles[qt]; !f {
		m = make(map[int]clusterLabelsEmbedder)
		cles[qt] = m
	}
	var cle clusterLabelsEmbedder
	if cle, f = m[n]; !f {
		switch qt {
		case plain:
			cle = &plainQuery{}
		case aggregator:
			cle = aggregatorQuery(createRange(n)...)
		case labeled:
			cle = queryWithLabels(createRange(n)...)
		}
		m[n] = cle
	}
	return cle
}

type plainQuery struct {
}

func (pq *plainQuery) embedClusterLabels(query string) (string, error) {
	return query + labelsPlaceholderBraces, nil
}

type complexQuery struct {
	rightBracketIndices []int
	rightBraceIndices   []int
}

func aggregatorQuery(indices ...int) clusterLabelsEmbedder {
	return getComplexQuery(indices, nil)
}

func queryWithLabels(indices ...int) clusterLabelsEmbedder {
	return getComplexQuery(nil, indices)
}

func getComplexQuery(rightBracketIndices, rightBraceIndices []int) clusterLabelsEmbedder {
	if len(rightBracketIndices) == 0 && len(rightBraceIndices) == 0 {
		panic("error: ComplexQuery called with no arguments")
	}
	return &complexQuery{
		rightBracketIndices: rightBracketIndices,
		rightBraceIndices:   rightBraceIndices,
	}
}

func (cq *complexQuery) embedClusterLabels(query string) (q string, err error) {
	/*
		if q, err = embedClusterLabels(query, RightBracket, cq.rightBracketIndices, labelsPlaceholderBraces); err == nil {
			q, err = embedClusterLabels(q, rightBrace, cq.rightBraceIndices, commaLabelsPlaceholder)
		}
	*/
	q, err = embedClusterLabels(query, rightBrace, cq.rightBraceIndices, commaLabelsPlaceholder)
	return
}

func embedClusterLabels(query string, search string, indices []int, embed string) (string, error) {
	if len(indices) == 0 {
		return query, nil
	}
	if search == Empty {
		return Empty, fmt.Errorf("embedClusterLabels: search string is Empty")
	}
	if !strings.Contains(query, search) {
		return Empty, fmt.Errorf("embedClusterLabels: query %s does not include search string %s", query, search)
	}
	ends := selectorEnds(query)
	var out strings.Builder
	start := 0
	for _, index := range indices {
		if index >= len(ends) {
			return Empty, fmt.Errorf("embedClusterLabels: requested selector index %d in query %s", index, query)
		}
		end := ends[index]
		out.WriteString(query[start:end])
		out.WriteString(embed)
		start = end
	}
	out.WriteString(query[start:])
	return out.String(), nil
}

func selectorEnds(query string) (ends []int) {
	var quote byte
	for i := 0; i < len(query); i++ {
		c := query[i]
		if quote != 0 {
			if c == '\\' && quote != '`' {
				i++
			} else if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '"', '\'', '`':
			quote = c
		case '#':
			for i+1 < len(query) && query[i+1] != '\n' {
				i++
			}
		case '}':
			ends = append(ends, i)
		}
	}
	return
}

type WorkloadQueryWrapper struct {
	Prefix, Suffix string
}

func (wqw *WorkloadQueryWrapper) Wrap(query string) string {
	return wqw.Prefix + query + wqw.Suffix
}

type WrapperGenerator func(string) string

func (wqw *WorkloadQueryWrapper) GenerateWrapper(wgPrefix, wgSuffix WrapperGenerator) (nwqw *WorkloadQueryWrapper) {
	if wqw != nil {
		nwqw = &WorkloadQueryWrapper{
			Prefix: generateOrOrigin(wqw.Prefix, wgPrefix),
			Suffix: generateOrOrigin(wqw.Suffix, wgSuffix),
		}
	}
	return
}

func generateOrOrigin(s string, wg WrapperGenerator) string {
	if wg == nil {
		return s
	} else {
		return wg(s)
	}
}

const (
	DefaultFmt = "%v"
)

func FormatRepeatedAuto(format string, v any, other ...any) string {
	n1 := strings.Count(format, DefaultFmt)
	n2 := len(other)
	n := n1 + n2
	if n == 0 {
		return format
	}
	args := make([]any, n1, n)
	for i := range n1 {
		args[i] = v
	}
	if n2 > 0 {
		args = append(args, other...)
	}
	return fmt.Sprintf(format, args...)
}

func DcgmExporterLabelReplace(query string) string {
	// DCGM exporter 4.6.0 renamed Hostname to hostname; prefer the new label when both exist.
	return LabelReplace(LabelReplace(query, Node, Hostname, HasValue), Node, hostname, HasValue)
}

// ExportedLabelsReplace maps the workload identity back onto the namespace, pod and container labels.
// Where the scrape is configured to enforce the namespace label (e.g. OpenShift user workload monitoring),
// Prometheus renames the exporter-provided namespace/pod/container labels to exported_namespace/exported_pod/exported_container
// and fills namespace/pod/container with those of the exporter itself. Each label is replaced only if its exported_ counterpart
// has a value, so this is a no-op on series which have no exported_ labels.
// It must be applied to the raw metric, before any aggregation which drops the exported_ labels.
func ExportedLabelsReplace(query string) string {
	return LabelReplace(LabelReplace(LabelReplace(query, Namespace, ExportedNamespace, HasValue), Pod, ExportedPod, HasValue), Container, ExportedContainer, HasValue)
}

func EphemeralExporterLabelReplace(query string) string {
	return LabelReplace(query, Node, NodeName, Always)
}

func AggOverTimeQuery(q string, agg string) string {
	return AggOverTimeQuerySubQueries(q, agg, Step, UnknownValue)
}

func AggOverTimeQuerySubQueries(q string, agg string, interval time.Duration, scrapeMultiplier int) string {
	var intervalSuffix string
	switch {
	case scrapeMultiplier == 0:
		intervalSuffix = colon
	case scrapeMultiplier > 0:
		intervalSuffix = fmt.Sprintf("%s%s%d", colon, Asterisk, scrapeMultiplier)
	}
	return fmt.Sprintf("%s(%s[%v%s])", AggOverTime(agg), q, interval, intervalSuffix)
}

type GpuQueryGenerator struct {
	F                WrapperGenerator
	UseSubquery      bool
	DcgmLabelReplace bool
	// ExportedLabelReplace applies ExportedLabelsReplace to the query result;
	// only valid if the query is not aggregated and so retains the exported_ labels
	ExportedLabelReplace bool
}

func (dqg *GpuQueryGenerator) GpuAggOverTimeQuery(q string, agg string) (qry string) {
	var sm int
	if dqg.UseSubquery {
		sm = 1
	} else {
		sm = UnknownValue
	}
	qry = generateOrOrigin(AggOverTimeQuerySubQueries(q, agg, Step, sm), dqg.F)
	if dqg.ExportedLabelReplace {
		qry = ExportedLabelsReplace(qry)
	}
	if dqg.DcgmLabelReplace {
		qry = DcgmExporterLabelReplace(qry)
	}
	return
}

func SafeUtilizationQuery(q string) string {
	return fmt.Sprintf("(%s <= 100)", q)
}

// SafeDcgmGpuUtilizationQuery is a query that checks if the GPU utilization is capped by 100%.
// Required as in some cases in the wild we've observed values like 100,000%, which mess up averaging and other calculations.
// Not clear if this was caused by a GPU which is pegged to 100% or an issue in DCGM exporter
var SafeDcgmGpuUtilizationQuery = SafeUtilizationQuery(DcgmExporterLabelReplace("DCGM_FI_DEV_GPU_UTIL{}"))

func PercentQuerySuffix(metric string, selector []string, onWhat ...string) string {
	return percentQuerySuffix(metric, selector, nil, onWhat...)
}

// ExportedPercentQuerySuffix is PercentQuerySuffix for a metric which may carry exported_ labels
func ExportedPercentQuerySuffix(metric string, selector []string, onWhat ...string) string {
	return percentQuerySuffix(metric, selector, ExportedLabelsReplace, onWhat...)
}

func percentQuerySuffix(metric string, selector []string, adjust WrapperGenerator, onWhat ...string) string {
	var suffixPrefix string
	if metric != Empty {
		what := JoinComma(onWhat...)
		var sel string
		if len(selector) == 2 {
			sel = fmt.Sprintf(`%s="%s"`, selector[0], selector[1])
		}
		suffixPrefix = fmt.Sprintf(` * on (%s) %s`, what, generateOrOrigin(fmt.Sprintf(`%s{%s}`, metric, sel), adjust))
	}
	return suffixPrefix + " / 100"
}

func DcgmPercentQuerySuffix(metric string, onWhat ...string) string {
	return PercentQuerySuffix(metric, []string{Resource, NvidiaGpuResource}, onWhat...)
}

// QuotaUsageQuery deduplicates scrapes and gives the preferred resource key precedence over its fallbacks.
func QuotaUsageQuery(metric, keys string, resources ...string) string {
	var queries []string
	for _, resource := range resources {
		queries = append(queries, fmt.Sprintf(`max by (%s) (%s{type="used",resource=%q})`, keys, metric, resource))
	}
	return "(" + strings.Join(queries, " or ") + ")"
}

var clusterCommentQueryAdjusters map[string]QueryAdjuster

func GetClusterCommentQueryAdapters() map[string]QueryAdjuster {
	if clusterCommentQueryAdjusters == nil {
		clusterCommentQueryAdjusters = make(map[string]QueryAdjuster, len(ClusterNames))
	}
	for _, cluster := range ClusterNames {
		clusterCommentQueryAdjusters[cluster] = func(query string) string {
			return query + fmt.Sprintf(ClusterCommentFmt, cluster)
		}
	}
	return clusterCommentQueryAdjusters
}

func ExcludeQueryByClusterComment(cluster string, query string) bool {
	return !strings.HasSuffix(query, fmt.Sprintf(ClusterCommentFmt, cluster))
}

// SplitQuery separates a query into a trimmed netQuery and a comment.
func SplitQuery(query string) (netQuery string, comment string) {
	before, after, found := strings.Cut(query, CommentCharacter)
	if found {
		comment = Space + CommentCharacter + after
	}
	netQuery = strings.TrimRight(before, SpaceTab)
	return
}
