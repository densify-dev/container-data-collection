package crq

import (
	"testing"

	"github.com/densify-dev/container-data-collection/internal/common"
	"github.com/prometheus/common/model"
)

func TestGetExistingQuotasSkipsExpiredAlias(t *testing.T) {
	const cluster = "test-crq-expired-alias"
	crqs[cluster] = map[string]*crq{
		"team-quota": {
			cpuLimit:        common.UnknownValue,
			cpuRequest:      common.UnknownValue,
			memLimit:        common.UnknownValue,
			memRequest:      common.UnknownValue,
			usageCpuLimit:   common.UnknownValue,
			usageCpuRequest: common.UnknownValue,
			usageMemLimit:   common.UnknownValue,
			usageMemRequest: common.UnknownValue,
			podsLimit:       common.UnknownValue,
			usagePodsLimit:  common.UnknownValue,
		},
	}
	t.Cleanup(func() { delete(crqs, cluster) })
	sample := func(resource, quotaType string, ts model.Time, value model.SampleValue) *model.SampleStream {
		return &model.SampleStream{
			Metric: model.Metric{
				labelCrq:        "team-quota",
				common.Resource: model.LabelValue(resource),
				common.Type:     model.LabelValue(quotaType),
			},
			Values: []model.SamplePair{{Timestamp: ts, Value: value}},
		}
	}
	getExistingQuotas(cluster, model.Matrix{
		sample(common.Cpu, common.Hard, 1000, 1),
		sample(common.RequestsCpu, common.Hard, 2000, 2),
		sample(common.Memory, common.Hard, 1000, 256*1024*1024),
		sample(common.RequestsMem, common.Hard, 2000, 512*1024*1024),
		sample(common.Pods, common.Hard, 1000, 10),
		sample(common.CountPods, common.Hard, 2000, 20),
	})
	q := crqs[cluster]["team-quota"]
	if q.cpuRequest != 2000 {
		t.Fatalf("cpuRequest = %d, want 2000", q.cpuRequest)
	}
	if q.memRequest != 512 {
		t.Fatalf("memRequest = %d, want 512", q.memRequest)
	}
	if q.podsLimit != 20 {
		t.Fatalf("podsLimit = %d, want 20", q.podsLimit)
	}
}
