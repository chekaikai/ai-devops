package metrics

import (
	"context"
	"hash/fnv"
	"math"
	"time"

	"github.com/pcxx/ops-platform/internal/clock"
	"github.com/pcxx/ops-platform/internal/ports"
)

// MockCollector 生成模拟指标，用于演示与前端联调。
//
// 两个设计约束：
//  1. 数值必须随主机名确定，不能每次刷新都跳变——否则看起来像真数据在抖，
//     反而更容易误判成「采集成功」；
//  2. Mode() 必须老实返回 "mock"，让前端能把「模拟数据」标出来。
//     上一版就是因为 mock 数据不标注，被误当成了真实指标。
type MockCollector struct{}

func NewMockCollector() *MockCollector { return &MockCollector{} }

func (c *MockCollector) Mode() string   { return "mock" }
func (c *MockCollector) Source() string { return "mock" }

func (c *MockCollector) QueryHosts(_ context.Context, hosts []ports.HostRef) (map[string]ports.HostMetrics, error) {
	out := make(map[string]ports.HostMetrics, len(hosts))
	now := time.Now()

	for _, host := range hosts {
		seed := hashOf(host.Name)
		// 以 5 分钟为周期做缓慢漂移，配合固定种子形成「稳定但会波动」的曲线。
		phase := float64(now.Unix()%300) / 300.0

		cpu := 18 + float64(seed%35) + 12*math.Sin(phase*2*math.Pi)
		mem := 35 + float64((seed/7)%40) + 6*math.Cos(phase*2*math.Pi)
		disk := 40 + float64((seed/13)%45)
		load := 0.4 + float64(seed%8)/4

		collectedAt := clock.Now()
		point := ports.MetricPoint{TS: collectedAt, CPUPct: clamp(cpu), MemPct: clamp(mem)}

		out[host.Name] = ports.HostMetrics{
			Host:        host.Name,
			CPUPct:      round(clamp(cpu), 1),
			MemPct:      round(clamp(mem), 1),
			DiskPct:     round(clamp(disk), 1),
			Load1:       round(load, 2),
			NetInMbps:   round(2+float64(seed%20), 1),
			NetOutMbps:  round(1+float64((seed/3)%15), 1),
			UptimeHours: 100 + int(seed%2000),
			Series:      []ports.MetricPoint{point, point},
			CollectedAt: collectedAt,
		}
	}
	return out, nil
}

func hashOf(s string) uint32 {
	h := fnv.New32a()
	_, _ = h.Write([]byte(s))
	return h.Sum32()
}

// clamp 把百分比钳在 0-100：mock 加了正弦波动后可能越界，
// 越界的值在前端进度条上会溢出容器。
func clamp(v float64) float64 {
	return math.Max(0, math.Min(100, v))
}
