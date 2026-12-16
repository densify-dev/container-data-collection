package rq

import (
	"testing"

	"github.com/densify-dev/container-data-collection/internal/common"
	"github.com/prometheus/common/model"
)

func TestGetExistingQuotasUsesTightestAliasAndPrefersPods(t *testing.T) {
	const cluster = "test-rq-aliases"
	t.Cleanup(func() { delete(resourceQuotas, cluster) })
	sample := func(resource, quotaType string, value model.SampleValue) *model.SampleStream {
		return &model.SampleStream{
			Metric: model.Metric{
				common.Namespace: "app",
				labelRQ:          "quota",
				common.Resource:  model.LabelValue(resource),
				common.Type:      model.LabelValue(quotaType),
			},
			Values: []model.SamplePair{{Value: value}},
		}
	}
	getExistingQuotas(cluster, model.Matrix{
		sample(common.Cpu, common.Hard, 1),
		sample(common.RequestsCpu, common.Hard, 2),
		sample(common.Memory, common.Hard, 256*1024*1024),
		sample(common.RequestsMem, common.Hard, 512*1024*1024),
		sample(common.Pods, common.Hard, 10),
		sample(common.CountPods, common.Hard, 20),
	})
	rq := resourceQuotas[cluster]["app"].rqs["quota"]
	if rq.cpuRequest != 1000 {
		t.Fatalf("cpuRequest = %d, want 1000", rq.cpuRequest)
	}
	if rq.memRequest != 256 {
		t.Fatalf("memRequest = %d, want 256", rq.memRequest)
	}
	if rq.podsLimit != 10 {
		t.Fatalf("podsLimit = %d, want 10", rq.podsLimit)
	}
}

func TestGetExistingQuotasSkipsExpiredAlias(t *testing.T) {
	const cluster = "test-rq-expired-alias"
	t.Cleanup(func() { delete(resourceQuotas, cluster) })
	sample := func(resource, quotaType string, ts model.Time, value model.SampleValue) *model.SampleStream {
		return &model.SampleStream{
			Metric: model.Metric{
				common.Namespace: "app",
				labelRQ:          "quota",
				common.Resource:  model.LabelValue(resource),
				common.Type:      model.LabelValue(quotaType),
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
	rq := resourceQuotas[cluster]["app"].rqs["quota"]
	if rq.cpuRequest != 2000 {
		t.Fatalf("cpuRequest = %d, want 2000", rq.cpuRequest)
	}
	if rq.memRequest != 512 {
		t.Fatalf("memRequest = %d, want 512", rq.memRequest)
	}
	if rq.podsLimit != 20 {
		t.Fatalf("podsLimit = %d, want 20", rq.podsLimit)
	}
}
