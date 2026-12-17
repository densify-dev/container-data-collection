package common

import (
	"slices"
	"testing"
)

func TestActiveGpuExportersPerCluster(t *testing.T) {
	oldGpuExporters := gpuExporters
	oldDcgm := dcgmExporterIndicators
	oldKubex := kubexGpuExporterIndicators
	t.Cleanup(func() {
		gpuExporters = oldGpuExporters
		dcgmExporterIndicators = oldDcgm
		kubexGpuExporterIndicators = oldKubex
	})

	// Mixed multi-cluster: cluster-a has both Kubex and DCGM, cluster-b is DCGM-only.
	gpuExporters = map[string][]string{
		KubexGpu: {"cluster-a"},
		Dcgm:     {"cluster-a", "cluster-b"},
	}
	kubexGpuExporterIndicators = map[string]bool{"cluster-a": true}
	dcgmExporterIndicators = map[string]bool{"cluster-a": true, "cluster-b": true}

	got := activeGpuExporters()
	if !slices.Equal(got, []string{KubexGpu, Dcgm}) {
		t.Fatalf("mixed clusters activeGpuExporters = %v, want [%s %s]", got, KubexGpu, Dcgm)
	}
	if getGpuExporterType("cluster-a") != KubexGpu || getGpuExporterType("cluster-b") != Dcgm {
		t.Fatalf("unexpected per-cluster exporter types: a=%q b=%q", getGpuExporterType("cluster-a"), getGpuExporterType("cluster-b"))
	}

	// Homogeneous cluster with both Kubex and DCGM: only Kubex is primary.
	gpuExporters = map[string][]string{
		KubexGpu: {"cluster-a"},
		Dcgm:     {"cluster-a"},
	}
	kubexGpuExporterIndicators = map[string]bool{"cluster-a": true}
	dcgmExporterIndicators = map[string]bool{"cluster-a": true}

	got = activeGpuExporters()
	if !slices.Equal(got, []string{KubexGpu}) {
		t.Fatalf("both-on-same-cluster activeGpuExporters = %v, want [%s]", got, KubexGpu)
	}
}
