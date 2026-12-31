package kubernetes

import (
	"testing"

	"github.com/prometheus/common/model"
)

func TestIsKnownBelowVersion(t *testing.T) {
	old := clusterKubernetesVersions
	clusterKubernetesVersions = make(map[string]*ClusterVersions)
	t.Cleanup(func() { clusterKubernetesVersions = old })

	sample := func(job, instance, ver, major, minor string) *model.SampleStream {
		return &model.SampleStream{Metric: model.Metric{
			"job":         model.LabelValue(job),
			"instance":    model.LabelValue(instance),
			"git_version": model.LabelValue(ver),
			"major":       model.LabelValue(major),
			"minor":       model.LabelValue(minor),
		}}
	}

	// Unknown cluster -> fail open (false).
	if IsKnownBelowVersion("unknown", 1, 32) {
		t.Fatal("unknown cluster should not be reported as known below 1.32")
	}

	// Empty detected versions -> fail open (false).
	getVersion("empty", model.Matrix{})
	if IsKnownBelowVersion("empty", 1, 32) {
		t.Fatal("cluster with no build_info samples should not be reported as known below 1.32")
	}

	// All nodes < 1.32 -> true.
	getVersion("pre-132", model.Matrix{
		sample("kubelet", "n1", "v1.30.4", "1", "30"),
		sample("kubelet", "n2", "v1.31.2", "1", "31"),
	})
	if !IsKnownBelowVersion("pre-132", 1, 32) {
		t.Fatal("1.30/1.31 cluster should be reported as known below 1.32")
	}

	// Rolling upgrade (1.31 + 1.32 nodes) -> max is 1.32 -> false.
	getVersion("mixed", model.Matrix{
		sample("kubelet", "n1", "v1.31.2", "1", "31"),
		sample("kubelet", "n2", "v1.32.0", "1", "32"),
	})
	if IsKnownBelowVersion("mixed", 1, 32) {
		t.Fatal("mixed 1.31/1.32 cluster should not be excluded")
	}

	// OpenShift singular job="apiserver" populates ApiServers so GetClusterVersion prefers min API server version.
	getVersion("ocp-upgrade", model.Matrix{
		sample("apiserver", "api-1", "v1.33.5", "1", "33"),
		sample("apiserver", "api-2", "v1.34.1", "1", "34"),
		sample("kubelet", "n1", "v1.34.1", "1", "34"),
	})
	if got := GetClusterVersion("ocp-upgrade"); got != "v1.33.5" {
		t.Fatalf("GetClusterVersion(ocp-upgrade) = %q, want v1.33.5", got)
	}

	// API server fallback when node build_info is absent.
	getVersion("apiserver-131", model.Matrix{sample("apiserver", "api-1", "v1.31.1", "1", "31")})
	if !IsKnownBelowVersion("apiserver-131", 1, 32) {
		t.Fatal("API-server-only 1.31 cluster should be reported as known below 1.32")
	}
	getVersion("apiserver-134", model.Matrix{sample("apiserver", "api-1", "v1.34.6", "1", "34")})
	if IsKnownBelowVersion("apiserver-134", 1, 32) {
		t.Fatal("API-server-only 1.34 cluster should not be reported as known below 1.32")
	}
}
