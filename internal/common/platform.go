package common

import (
	"fmt"
	"regexp"
	"strings"
	"sync"
)

type ObservabilityPlatform string

const (
	UnknownPlatform               ObservabilityPlatform = Empty
	AWSManagedPrometheus          ObservabilityPlatform = "AWS Managed Prometheus"
	AzureMonitorManagedPrometheus ObservabilityPlatform = "Azure Monitor Managed Prometheus"
	GoogleManagedPrometheus       ObservabilityPlatform = "Google Managed Prometheus"
	GrafanaCloud                  ObservabilityPlatform = "Grafana Cloud"
)

const (
	workspaceAMPPattern = "aps-workspaces"
	fqdnAzMP            = "prometheus.monitor.azure.com"
	domainGMP           = "monitoring.googleapis.com"
	fqdnGrafanaCloud    = "grafana.net"
)

var op ObservabilityPlatform
var opqa QueryAdjuster
var onceOp sync.Once

func GetObservabilityPlatform() ObservabilityPlatform {
	onceOp.Do(func() {
		op = getObservabilityPlatform()
		opqa = platformQueryAdjusters[op]
	})
	return op
}

func GetObservabilityPlatformQueryAdjuster() QueryAdjuster {
	_ = GetObservabilityPlatform()
	return opqa
}

func getObservabilityPlatform() ObservabilityPlatform {
	host := strings.ToLower(Params.Prometheus.UrlConfig.Host)
	if Params.Prometheus.SigV4Config != nil || strings.HasPrefix(host, workspaceAMPPattern) {
		return AWSManagedPrometheus
	}
	if strings.HasSuffix(host, fqdnAzMP) {
		return AzureMonitorManagedPrometheus
	}
	if strings.HasPrefix(host, domainGMP) {
		return GoogleManagedPrometheus
	}
	if strings.Contains(host, fqdnGrafanaCloud) && Params.Prometheus.UrlConfig.Password != Empty {
		return GrafanaCloud
	}
	return UnknownPlatform
}

const (
	// balancedParens pattern matches balanced parentheses. It can handle multiple levels of nesting.
	balancedParens = `\((?:[^()]*|\((?:[^()]*|\([^()]*\))*\))*\)`
)

var (
	platformQueryAdjusters = map[ObservabilityPlatform]QueryAdjuster{GoogleManagedPrometheus: gmpQueryAdjuster}
	metricPrefixes         = []string{exporters[ksm].getPrefix()}
	gmpMetricRe            = buildGmpMetricRegex()
	gmpRe                  = buildGmpRegex()
)

func nonCapturingGroup(s string) string {
	return fmt.Sprintf(`(?:%s)`, s)
}

func gmpMetricPatterns() []string {
	var patterns = make([]string, 0, len(metricPrefixes))
	for _, prefix := range metricPrefixes {
		metricPattern := fmt.Sprintf(`%s[a-zA-Z0-9_:]*\{[^}]*\}(\[[^\]]+\])?`, prefix)
		patterns = append(patterns, nonCapturingGroup(metricPattern))
	}
	return patterns
}

func buildGmpMetricRegex() *regexp.Regexp {
	return regexp.MustCompile(strings.Join(gmpMetricPatterns(), "|"))
}

func buildGmpRegex() *regexp.Regexp {
	// overTimePattern matches an `_over_time` and uses the balanced parentheses pattern
	// to correctly find the function's end.
	overTimePattern := fmt.Sprintf(`[a-zA-Z0-9_]+%s\s*%s`, OverTimeSuffix, balancedParens)
	var patterns = make([]string, 0, len(metricPrefixes)+1)
	patterns = append(patterns, nonCapturingGroup(overTimePattern))
	patterns = append(patterns, gmpMetricPatterns()...)
	combinedPattern := strings.Join(patterns, "|")
	return regexp.MustCompile(combinedPattern)
}

func wrapGmpExportedLabels(expr string) string {
	return LabelReplace(LabelReplace(expr, Namespace, ExportedNamespace, HasValue), Pod, ExportedPod, HasValue)
}

func isSubqueryOverTime(match string) bool {
	open := strings.Index(match, leftBracket)
	if open == -1 || !strings.HasSuffix(match, RightBracket) {
		return false
	}
	body := match[open+1 : len(match)-1]
	j, k := intervalInFunctionBody(body)
	return j > -1 && strings.Contains(body[j+1:k], colon)
}

// GmpQueryAdjuster rewrites kube-state-metrics selectors in query to map GMP exported_namespace and exported_pod labels.
func GmpQueryAdjuster(query string) string {
	return gmpQueryAdjuster(query)
}

// gmpQueryAdjuster finds all matches of the regex gmpKsmRe in the query,
// and applies double label replace prepends to each match, unless it's an over-time match
// with no kube-state-metrics metric
func gmpQueryAdjuster(query string) string {
	return gmpRe.ReplaceAllStringFunc(query, func(match string) string {
		// IMPORTANT CHECK: If we matched an `_over_time` function, we must double-check
		// that it actually contains a kube-state-metrics metric. This prevents false positives on
		// complex queries where the regex might over-match.
		if strings.HasSuffix(match, RightBracket) && strings.Contains(match, OverTimeSuffix) {
			var found bool
			for _, metricPrefix := range metricPrefixes {
				if found = strings.Contains(match, metricPrefix); found {
					break
				}
			}
			if !found {
				// This was a faulty match (e.g., `max_over_time(node_exporter_metric{})`).
				// Return it unchanged.
				return match
			}
			// For `_over_time` over a `[range:step]` subquery, inner selectors are instant vectors
			// (often aggregated with `max by (...)` which drops `exported_*`), so wrap inner selectors directly.
			if isSubqueryOverTime(match) {
				return gmpMetricRe.ReplaceAllStringFunc(match, wrapGmpExportedLabels)
			}
		}
		// For all valid matches (either the `_over_time` with a kube-state-metrics or DCGM metric,
		// or a raw kube-state-metrics or DCGM metric), apply the wrapper.
		return wrapGmpExportedLabels(match)
	})
}
