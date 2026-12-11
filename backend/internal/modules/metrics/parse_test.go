package metrics

import (
	"strings"
	"testing"
)

// sampleOutput 模拟一次真实的远端脚本输出。
// 注意 /proc/stat 行里那个字面量 "cpu"：解析时必须跳过它，
// 否则会被当成数值字段处理，把整行算错——Node 版就踩过这个坑。
const sampleOutput = `CPU1 cpu  100 0 100 800 0 0 0 0
CPU2 cpu  150 0 150 900 0 0 0 0
NET1 1000 2000
NET2 1000000 2000000
MEM 8000000 2000000
DISK 42%
LOAD 0.85
UPTIME 7200
HOSTNAME web-01`

func TestParseSnapshot(t *testing.T) {
	got, err := ParseSnapshot("web-01", sampleOutput)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}

	// total1=1000, total2=1200 → delta=200；idle1=800, idle2=900 → idleDelta=100
	// CPU 使用率 = (1 - 100/200) * 100 = 50%
	if got.CPUPct != 50 {
		t.Errorf("CPU 使用率 = %v，期望 50", got.CPUPct)
	}

	// (1 - 2000000/8000000) * 100 = 75%
	if got.MemPct != 75 {
		t.Errorf("内存使用率 = %v，期望 75", got.MemPct)
	}

	if got.DiskPct != 42 {
		t.Errorf("磁盘使用率 = %v，期望 42", got.DiskPct)
	}
	if got.Load1 != 0.85 {
		t.Errorf("负载 = %v，期望 0.85", got.Load1)
	}
	if got.UptimeHours != 2 {
		t.Errorf("运行时长 = %v 小时，期望 2", got.UptimeHours)
	}

	// rx: (1000000-1000)*8/0.6/1e6 = 13.32 → 13.3
	// tx: (2000000-2000)*8/0.6/1e6 = 26.64 → 26.6
	if got.NetInMbps != 13.3 {
		t.Errorf("入流量 = %v Mbps，期望 13.3", got.NetInMbps)
	}
	if got.NetOutMbps != 26.6 {
		t.Errorf("出流量 = %v Mbps，期望 26.6", got.NetOutMbps)
	}

	if got.Host != "web-01" {
		t.Errorf("主机名 = %q，期望 web-01", got.Host)
	}
	if got.CollectedAt == "" {
		t.Error("采集时间不能为空")
	}
	if len(got.Series) != 2 {
		t.Errorf("序列点数量 = %d，期望 2（前端需要两点才能画线）", len(got.Series))
	}
}

// TestParseCPULineSkipsLiterals 专门守护「跳过 CPU1 前缀与 cpu 字面量」这个细节。
func TestParseCPULineSkipsLiterals(t *testing.T) {
	cases := []struct {
		name      string
		line      string
		wantOK    bool
		wantTotal float64
		wantIdle  float64
	}{
		{"标准行", "CPU1 cpu  1 2 3 4 5 6 7 8", true, 36, 9},
		{"字段不足", "CPU1 cpu 1 2 3", false, 0, 0},
		{"空行", "", false, 0, 0},
		{"含非数字", "CPU1 cpu 1 2 x 4 5", false, 0, 0},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := parseCPULine(c.line)
			if ok != c.wantOK {
				t.Fatalf("ok = %v，期望 %v", ok, c.wantOK)
			}
			if !ok {
				return
			}
			if got.total != c.wantTotal {
				t.Errorf("total = %v，期望 %v", got.total, c.wantTotal)
			}
			if got.idle != c.wantIdle {
				t.Errorf("idle = %v，期望 %v", got.idle, c.wantIdle)
			}
		})
	}
}

func TestParseSnapshotRejectsMissingSections(t *testing.T) {
	cases := map[string]string{
		"缺 /proc/stat":    "MEM 1 1\nDISK 10%\n",
		"缺 /proc/meminfo": "CPU1 cpu 1 2 3 4 5 6 7 8\nCPU2 cpu 2 2 3 5 5 6 7 8\n",
	}

	for name, output := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseSnapshot("h", output); err == nil {
				t.Fatal("期望报错，实际解析成功")
			}
		})
	}
}

// TestParseSnapshotClampsNegativeNetwork 网卡计数溢出时应钳到 0，而不是展示负流量。
func TestParseSnapshotClampsNegativeNetwork(t *testing.T) {
	output := strings.Replace(sampleOutput, "NET2 1000000 2000000", "NET2 10 20", 1)
	got, err := ParseSnapshot("h", output)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if got.NetInMbps < 0 || got.NetOutMbps < 0 {
		t.Errorf("流量不应为负: in=%v out=%v", got.NetInMbps, got.NetOutMbps)
	}
}
