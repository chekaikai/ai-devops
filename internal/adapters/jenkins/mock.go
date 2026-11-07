// Package jenkins 提供 CI 能力的两种实现：模拟与真实 Jenkins。
package jenkins

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/pcxx/ops-platform/internal/ports"
)

// Mock 是确定性的模拟 Jenkins：
// 同样的入参在固定时间后必然成功，日志按时间推进逐行吐出，
// 便于前端联调和流水线测试，不会出现「有时成功有时失败」的抖动。
type Mock struct {
	mu     sync.Mutex
	seq    int
	builds map[string]*mockBuild
}

type mockBuild struct {
	job      string
	buildNo  int
	version  string
	started  time.Time
	finished bool
}

func NewMock() *Mock {
	return &Mock{builds: make(map[string]*mockBuild)}
}

// TriggerBuild 分配构建号并记录起始时间。
func (m *Mock) TriggerBuild(_ context.Context, job string, params map[string]string) (ports.BuildRef, error) {
	if strings.TrimSpace(job) == "" {
		return ports.BuildRef{}, fmt.Errorf("Jenkins 任务名不能为空")
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	m.seq++
	buildNo := 40 + m.seq
	key := buildKey(job, buildNo)
	m.builds[key] = &mockBuild{
		job:     job,
		buildNo: buildNo,
		version: params["VERSION"],
		started: time.Now(),
	}
	return ports.BuildRef{QueueID: fmt.Sprintf("queue-%d", buildNo), BuildNo: buildNo}, nil
}

// GetBuildStatus 依据已过时间模拟构建过程：约 4 秒后成功。
func (m *Mock) GetBuildStatus(_ context.Context, job string, buildNo int) (ports.BuildStatus, error) {
	m.mu.Lock()
	build, ok := m.builds[buildKey(job, buildNo)]
	m.mu.Unlock()
	if !ok {
		return ports.BuildStatus{}, fmt.Errorf("构建 #%d 不存在", buildNo)
	}

	elapsed := time.Since(build.started)
	lines := []string{
		"[Pipeline] Start of Pipeline",
		"[Pipeline] stage: Checkout",
		fmt.Sprintf("[Pipeline] git checkout master (version=%s)", build.version),
		"[Pipeline] stage: Build",
		"[Pipeline] mvn -B clean package -DskipTests",
		"BUILD SUCCESS",
	}

	// 每 700ms 推进一步，最多吐完全部行。
	shown := int(elapsed / (700 * time.Millisecond))
	if shown > len(lines) {
		shown = len(lines)
	}
	log := strings.Join(lines[:shown], "\n")

	const doneAfter = 4 * time.Second
	if elapsed < doneAfter {
		return ports.BuildStatus{Building: true, Log: log}, nil
	}
	return ports.BuildStatus{Building: false, Result: "SUCCESS", Log: strings.Join(lines, "\n")}, nil
}

func buildKey(job string, buildNo int) string {
	return fmt.Sprintf("%s#%d", job, buildNo)
}
