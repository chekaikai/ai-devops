// Package metrics 把「原始采集数据」变成「业务可用的指标」：解析、聚合、缓存、健康度判定。
//
// 与 connectivity 的分工：那边只管把命令发出去拿到字符串，
// 这边只关心字符串怎么变成 CPU / 内存 / 磁盘这些有意义的数字。
package metrics

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/pcxx/ops-platform/internal/clock"
	"github.com/pcxx/ops-platform/internal/ports"
)

// sampleIntervalSec 是两次 /proc/stat 采样之间的间隔。
// 太小会让 CPU 使用率噪声过大，太大则增加单次采集耗时（几百台机器时很明显）。
const sampleIntervalSec = 0.6

// remoteScript 在目标机执行一次即可拿到全部指标。
//
// 设计要点：
//   - 用 POSIX sh，不依赖 bash（CentOS 7 / Alpine / Ubuntu 都能跑）；
//   - 两次采样放在同一条 SSH 会话里完成，避免建两条连接；
//   - 每行带固定前缀，解析侧按前缀取值，顺序变化也不影响。
var remoteScript = fmt.Sprintf(`line1=$(head -1 /proc/stat)
rx1=$(awk -F'[: ]+' '/:/&&!/^ *lo:/{rx+=$3;tx+=$11}END{print rx,tx}' /proc/net/dev)
sleep %g
line2=$(head -1 /proc/stat)
rx2=$(awk -F'[: ]+' '/:/&&!/^ *lo:/{rx+=$3;tx+=$11}END{print rx,tx}' /proc/net/dev)
echo "CPU1 $line1"
echo "CPU2 $line2"
echo "NET1 $rx1"
echo "NET2 $rx2"
awk '/^MemTotal:/{t=$2}/^MemAvailable:/{a=$2}END{print "MEM",t,a}' /proc/meminfo
df -kP / | awk 'NR==2{print "DISK",$5}'
echo "LOAD $(cut -d' ' -f1 /proc/loadavg)"
echo "UPTIME $(cut -d' ' -f1 /proc/uptime)"
echo "HOSTNAME $(hostname)"`, sampleIntervalSec)

// ParseSnapshot 解析远端脚本输出。
//
// 单独导出是为了能写单元测试——Node 版曾在这里出过一个隐蔽 bug：
// 切分时少跳过一个字段，把字面量 "cpu" 当成数值累加，导致 CPU 使用率恒为 0。
// 这类问题只有靠测试才能长期防住。
func ParseSnapshot(hostName, output string) (ports.HostMetrics, error) {
	lines := strings.Split(output, "\n")

	cpu1, ok1 := parseCPULine(findLine(lines, "CPU1 "))
	cpu2, ok2 := parseCPULine(findLine(lines, "CPU2 "))
	if !ok1 || !ok2 {
		return ports.HostMetrics{}, fmt.Errorf("未读取到 /proc/stat")
	}

	totalDelta := cpu2.total - cpu1.total
	idleDelta := cpu2.idle - cpu1.idle
	cpuPct := 0.0
	if totalDelta > 0 {
		cpuPct = round((1-idleDelta/totalDelta)*100, 1)
	}

	var netIn, netOut float64
	net1, nok1 := parseNetLine(findLine(lines, "NET1 "))
	net2, nok2 := parseNetLine(findLine(lines, "NET2 "))
	if nok1 && nok2 {
		// 字节差值 × 8 得比特，再除以秒数得 bps，最后换成 Mbps。
		netIn = round(((net2.rx-net1.rx)*8)/sampleIntervalSec/1e6, 1)
		netOut = round(((net2.tx-net1.tx)*8)/sampleIntervalSec/1e6, 1)
	}
	// 网卡计数溢出（32 位系统或容器重建）会算出负数，钳到 0 比展示负流量诚实。
	if netIn < 0 {
		netIn = 0
	}
	if netOut < 0 {
		netOut = 0
	}

	memLine := findLine(lines, "MEM ")
	if memLine == "" {
		return ports.HostMetrics{}, fmt.Errorf("未读取到 /proc/meminfo")
	}
	memFields := strings.Fields(memLine)
	if len(memFields) < 3 {
		return ports.HostMetrics{}, fmt.Errorf("meminfo 行格式异常: %q", memLine)
	}
	memTotal, _ := strconv.ParseFloat(memFields[1], 64)
	memAvail, _ := strconv.ParseFloat(memFields[2], 64)
	memPct := 0.0
	if memTotal > 0 {
		memPct = round((1-memAvail/memTotal)*100, 1)
	}

	diskPct := 0.0
	if line := findLine(lines, "DISK "); line != "" {
		fields := strings.Fields(line)
		if len(fields) >= 2 {
			diskPct = round(parseFloat(strings.TrimSuffix(fields[1], "%")), 1)
		}
	}

	load1 := 0.0
	if line := findLine(lines, "LOAD "); line != "" {
		fields := strings.Fields(line)
		if len(fields) >= 2 {
			load1 = round(parseFloat(fields[1]), 2)
		}
	}

	uptimeHours := 0
	if line := findLine(lines, "UPTIME "); line != "" {
		fields := strings.Fields(line)
		if len(fields) >= 2 {
			if secs := parseFloat(fields[1]); secs > 0 {
				uptimeHours = int(math.Round(secs / 3600))
			}
		}
	}

	collectedAt := clock.Now()
	// SSH 采集只有当前快照，没有历史序列。
	// 给两个相同点让前端画出平线，表示「这是实时值、不是趋势」。
	point := ports.MetricPoint{TS: collectedAt, CPUPct: cpuPct, MemPct: memPct}

	return ports.HostMetrics{
		Host:        hostName,
		CPUPct:      cpuPct,
		MemPct:      memPct,
		DiskPct:     diskPct,
		Load1:       load1,
		NetInMbps:   netIn,
		NetOutMbps:  netOut,
		UptimeHours: uptimeHours,
		Series:      []ports.MetricPoint{point, point},
		CollectedAt: collectedAt,
	}, nil
}

type cpuSample struct {
	total float64
	idle  float64
}

// parseCPULine 解析 "CPU1 cpu  user nice system idle iowait irq softirq steal ..."。
//
// 关键点：必须跳过前两段（我们自己加的前缀 "CPU1" 和 /proc/stat 的字面量 "cpu"），
// 从第三段开始才是数值。
func parseCPULine(line string) (cpuSample, bool) {
	if line == "" {
		return cpuSample{}, false
	}
	parts := strings.Fields(line)
	if len(parts) < 3 {
		return cpuSample{}, false
	}

	values := make([]float64, 0, len(parts)-2)
	for _, raw := range parts[2:] {
		v, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			return cpuSample{}, false
		}
		values = append(values, v)
	}
	if len(values) < 4 {
		return cpuSample{}, false
	}

	var total float64
	for _, v := range values {
		total += v
	}
	// idle 与 iowait 都算「空闲」：iowait 高说明在等 IO 而不是在算，
	// 计入繁忙会让一块慢盘把 CPU 使用率顶满，误导判断。
	idle := values[3]
	if len(values) > 4 {
		idle += values[4]
	}
	return cpuSample{total: total, idle: idle}, true
}

type netSample struct {
	rx float64
	tx float64
}

func parseNetLine(line string) (netSample, bool) {
	if line == "" {
		return netSample{}, false
	}
	fields := strings.Fields(line)
	if len(fields) < 3 {
		return netSample{}, false
	}
	rx, err1 := strconv.ParseFloat(fields[1], 64)
	tx, err2 := strconv.ParseFloat(fields[2], 64)
	if err1 != nil || err2 != nil {
		return netSample{}, false
	}
	return netSample{rx: rx, tx: tx}, true
}

func findLine(lines []string, prefix string) string {
	for _, line := range lines {
		if strings.HasPrefix(line, prefix) {
			return line
		}
	}
	return ""
}

func parseFloat(s string) float64 {
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil {
		return 0
	}
	return v
}

func round(value float64, digits int) float64 {
	factor := math.Pow(10, float64(digits))
	return math.Round(value*factor) / factor
}
