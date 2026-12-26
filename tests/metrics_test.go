//go:build integration

package tests

import (
	"github.com/prometheus/client_golang/prometheus"
	"testing"
)

// metricValue 读取指定标签的计数或仪表值，直方图返回样本数，尚未生成的序列视为零。
func metricValue(t *testing.T, g prometheus.Gatherer, name string, labels ...string) float64 {
	t.Helper()
	families, err := g.Gather()
	if err != nil {
		t.Fatal(err)
	}
	if len(labels)%2 != 0 {
		t.Fatal("指标标签需要成对给出")
	}
	for _, f := range families {
		if f.GetName() != name {
			continue
		}
		for _, sample := range f.GetMetric() {
			if len(sample.GetLabel())*2 != len(labels) {
				continue
			}
			matched := 0
			for i := 0; i < len(labels); i += 2 {
				for _, label := range sample.GetLabel() {
					if label.GetName() == labels[i] && label.GetValue() == labels[i+1] {
						matched++
					}
				}
			}
			if matched*2 != len(labels) {
				continue
			}
			switch {
			case sample.Counter != nil:
				return sample.Counter.GetValue()
			case sample.Gauge != nil:
				return sample.Gauge.GetValue()
			case sample.Histogram != nil:
				return float64(sample.Histogram.GetSampleCount())
			default:
				t.Fatal("不支持的指标类型")
			}
		}
	}
	return 0
}
