// Package ansible 提供配置下发与批量执行能力。
package ansible

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/pcxx/ops-platform/internal/ports"
)

// Mock 模拟 ansible-playbook 的执行结果。
//
// 输出格式刻意贴近真实 ansible（PLAY / TASK / PLAY RECAP），
// 这样前端日志面板的排版在 mock 与真实之间不会有视觉跳变。
type Mock struct{}

func NewMock() *Mock { return &Mock{} }

func (m *Mock) RunPlaybook(ctx context.Context, req ports.PlaybookRequest) (ports.PlaybookResult, error) {
	select {
	case <-ctx.Done():
		return ports.PlaybookResult{Status: "failed", Output: "任务被取消"}, ctx.Err()
	case <-time.After(700 * time.Millisecond):
	}

	// 目标组形如 web-prod，拆出业务组与环境，让模拟输出更像真的。
	group, env, _ := strings.Cut(req.Limit, "-")

	var log strings.Builder
	fmt.Fprintf(&log, "PLAY [%s] %s\n\n", req.Playbook, strings.Repeat("*", 30))
	fmt.Fprintf(&log, "TASK [Gathering Facts] %s\n", strings.Repeat("*", 20))
	fmt.Fprintf(&log, "ok: [%s-node-01]\n", group)
	fmt.Fprintf(&log, "ok: [%s-node-02]\n\n", group)

	for _, key := range sortedKeys(req.ExtraVars) {
		fmt.Fprintf(&log, "TASK [apply %s=%s] %s\n", key, req.ExtraVars[key], strings.Repeat("*", 12))
		fmt.Fprintf(&log, "changed: [%s-node-01]\n", group)
		fmt.Fprintf(&log, "changed: [%s-node-02]\n\n", group)
	}

	fmt.Fprintf(&log, "TASK [reload service] %s\n", strings.Repeat("*", 22))
	fmt.Fprintf(&log, "changed: [%s-node-01] => {\"env\": \"%s\"}\n", group, env)
	fmt.Fprintf(&log, "changed: [%s-node-02] => {\"env\": \"%s\"}\n\n", group, env)

	fmt.Fprintf(&log, "PLAY RECAP %s\n", strings.Repeat("*", 38))
	fmt.Fprintf(&log, "%s-node-01 : ok=5 changed=2 failed=0\n", group)
	fmt.Fprintf(&log, "%s-node-02 : ok=5 changed=2 failed=0\n", group)

	return ports.PlaybookResult{
		Status:   "success",
		TaskID:   fmt.Sprintf("task-%d", time.Now().UnixMilli()),
		Output:   log.String(),
	}, nil
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	// 固定顺序，保证模拟输出可复现（map 遍历顺序是随机的）。
	for i := 1; i < len(keys); i++ {
		for j := i; j > 0 && keys[j] < keys[j-1]; j-- {
			keys[j], keys[j-1] = keys[j-1], keys[j]
		}
	}
	return keys
}
