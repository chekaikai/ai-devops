package engine

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/pcxx/ops-platform/internal/clock"
	"github.com/pcxx/ops-platform/internal/pipeline/events"
	"github.com/pcxx/ops-platform/internal/pipeline/model"
	"github.com/pcxx/ops-platform/internal/pipeline/plugins"
	"github.com/pcxx/ops-platform/internal/pipeline/plugins/builtin"
)

// ── 内存存储 ────────────────────────────────────────────────

type memStore struct {
	mu        sync.Mutex
	ex        *model.Execution
	stages    []*model.StageExecution
	steps     map[string]*model.StepExecution
	approvals map[string]*model.Approval
	artifacts []*model.Artifact
	vars      map[string]string
	secrets   map[string]bool
	events    []events.Event
}

func newMemStore(def model.Definition, vars map[string]string, secrets map[string]bool) *memStore {
	m := &memStore{
		ex: &model.Execution{
			ID:           "exec-1",
			PipelineID:   "pipe-1",
			PipelineName: "test",
			VersionID:    "ver-1",
			Version:      1,
			Status:       model.StatusQueued,
			Snapshot:     def,
			CreatedAt:    clock.Now(),
			Variables:    map[string]string{},
		},
		steps:     make(map[string]*model.StepExecution, 8),
		approvals: make(map[string]*model.Approval, 2),
		vars:      vars,
		secrets:   secrets,
	}
	for i, stage := range def.Stages {
		m.stages = append(m.stages, &model.StageExecution{
			ID: "stage-" + stage.Key, ExecutionID: m.ex.ID, StageKey: stage.Key,
			Name: stage.Name, Seq: i + 1, Status: model.StatusPending,
		})
		for _, step := range stage.Steps {
			m.steps[step.Key] = &model.StepExecution{
				ID: "step-" + step.Key, ExecutionID: m.ex.ID, StageKey: stage.Key, StepKey: step.Key,
				Name: step.Name, Plugin: step.Plugin, Status: model.StatusPending, ContinueOnError: step.ContinueOnError,
			}
		}
	}
	return m
}

func (m *memStore) LoadExecution(context.Context, string) (*model.Execution, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.ex, nil
}

func (m *memStore) LoadStages(context.Context, string) ([]*model.StageExecution, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.stages, nil
}

func (m *memStore) LoadSteps(context.Context, string) (map[string]*model.StepExecution, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	// 返回副本：引擎在批次里写的是自己的工作 map，
	// 仓储的 SaveStep 写的是存储 map，两者不能是同一个（生产环境天然分离）。
	out := make(map[string]*model.StepExecution, len(m.steps))
	for key, st := range m.steps {
		out[key] = st
	}
	return out, nil
}

func (m *memStore) LoadApproval(_ context.Context, _, stepKey string) (*model.Approval, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.approvals[stepKey], nil
}

func (m *memStore) LoadVariables(context.Context, string) (map[string]string, map[string]bool, error) {
	return m.vars, m.secrets, nil
}

func (m *memStore) Update(_ context.Context, _ string, fn func(tx Tx) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return fn(&memTx{store: m})
}

func (m *memStore) stepStatus(key string) model.Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.steps[key].Status
}

func (m *memStore) execStatus() model.Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.ex.Status
}

func (m *memStore) hasEvent(eventType string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, ev := range m.events {
		if ev.Type == eventType {
			return true
		}
	}
	return false
}

type memTx struct{ store *memStore }

func (t *memTx) SaveExecution(_ context.Context, ex *model.Execution) error {
	t.store.ex = ex
	return nil
}

func (t *memTx) SaveStage(_ context.Context, st *model.StageExecution) error {
	for i, existing := range t.store.stages {
		if existing.StageKey == st.StageKey {
			t.store.stages[i] = st
			return nil
		}
	}
	t.store.stages = append(t.store.stages, st)
	return nil
}

func (t *memTx) SaveStep(_ context.Context, st *model.StepExecution) error {
	t.store.steps[st.StepKey] = st
	return nil
}

func (t *memTx) AddArtifact(_ context.Context, a *model.Artifact) error {
	t.store.artifacts = append(t.store.artifacts, a)
	return nil
}

func (t *memTx) RequestApproval(_ context.Context, a *model.Approval) error {
	if _, exists := t.store.approvals[a.StepKey]; !exists {
		t.store.approvals[a.StepKey] = a
	}
	return nil
}

func (t *memTx) AppendEvent(_ context.Context, ev *events.Event) error {
	ev.ID = int64(len(t.store.events) + 1)
	t.store.events = append(t.store.events, *ev)
	return nil
}

// ── 采集器 ──────────────────────────────────────────────────

type memEmitter struct {
	mu     sync.Mutex
	events []events.Event
}

func (e *memEmitter) Publish(_ context.Context, ev events.Event) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.events = append(e.events, ev)
}

type testPlugin struct {
	name string
	fn   func(ctx context.Context, input map[string]any) (map[string]any, error)
}

func (p testPlugin) Name() string    { return p.name }
func (p testPlugin) Version() string { return "v1" }
func (p testPlugin) Execute(ctx context.Context, input map[string]any) (map[string]any, error) {
	return p.fn(ctx, input)
}

func newTestEngine(t *testing.T, def model.Definition, vars, secrets map[string]string, extra ...plugins.Plugin) (*Engine, *memStore) {
	t.Helper()
	secretFlags := map[string]bool{}
	for key := range secrets {
		secretFlags[key] = true
	}
	reg := plugins.NewRegistry()
	if err := builtin.Register(reg); err != nil {
		t.Fatal(err)
	}
	for _, p := range extra {
		if err := reg.Register(p); err != nil {
			t.Fatal(err)
		}
	}
	e := New(newMemStore(def, vars, secretFlags), plugins.NewManager(reg, 5*time.Second, slog.Default()), &memEmitter{}, slog.Default())
	e.retryBase = 5 * time.Millisecond
	return e, e.store.(*memStore)
}

// ── 用例 ────────────────────────────────────────────────────

func TestExecuteLinearSuccess(t *testing.T) {
	def := defOf(
		stageOf("build", stepOf("compile")),
		stageOf("deploy", stepOf("ship", "compile")),
	)
	e, store := newTestEngine(t, def, nil, nil)
	if err := e.Execute(context.Background(), "exec-1"); err != nil {
		t.Fatal(err)
	}
	if got := store.execStatus(); got != model.StatusSuccess {
		t.Fatalf("执行状态 = %s, want success", got)
	}
	for _, key := range []string{"compile", "ship"} {
		if got := store.stepStatus(key); got != model.StatusSuccess {
			t.Fatalf("步骤 %s = %s", key, got)
		}
	}
	store.mu.Lock()
	for _, stage := range store.stages {
		if stage.Status != model.StatusSuccess {
			t.Errorf("阶段 %s = %s", stage.StageKey, stage.Status)
		}
	}
	store.mu.Unlock()
	for _, ev := range []string{events.TypeExecutionStarted, events.TypeStepStarted, events.TypeStepSucceeded, events.TypeExecutionSucceeded} {
		if !store.hasEvent(ev) {
			t.Errorf("缺少事件 %s", ev)
		}
	}
}

func TestExecuteRunsIndependentStepsInParallel(t *testing.T) {
	var (
		mu        sync.Mutex
		active    int
		maxActive int
	)
	probe := testPlugin{name: "probe", fn: func(context.Context, map[string]any) (map[string]any, error) {
		mu.Lock()
		active++
		if active > maxActive {
			maxActive = active
		}
		mu.Unlock()
		time.Sleep(50 * time.Millisecond)
		mu.Lock()
		active--
		mu.Unlock()
		return nil, nil
	}}
	def := defOf(stageOf("s",
		model.Step{Key: "a", Name: "a", Plugin: "probe"},
		model.Step{Key: "b", Name: "b", Plugin: "probe"},
		model.Step{Key: "c", Name: "c", Plugin: "probe", Needs: []string{"a", "b"}},
	))
	e, store := newTestEngine(t, def, nil, nil, probe)
	if err := e.Execute(context.Background(), "exec-1"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	got := maxActive
	mu.Unlock()
	if got < 2 {
		t.Fatalf("无依赖步骤应并行执行，最大并发 = %d", got)
	}
	if store.stepStatus("c") != model.StatusSuccess {
		t.Fatalf("c 应成功")
	}
}

func TestExecuteFailureSkipsDownstream(t *testing.T) {
	boom := testPlugin{name: "boom", fn: func(context.Context, map[string]any) (map[string]any, error) {
		return nil, errors.New("编译失败")
	}}
	def := defOf(stageOf("s",
		model.Step{Key: "a", Name: "a", Plugin: "boom"},
		model.Step{Key: "b", Name: "b", Plugin: "echo", Needs: []string{"a"}},
		model.Step{Key: "c", Name: "c", Plugin: "echo", Needs: []string{"a"}, Condition: "always()"},
	))
	e, store := newTestEngine(t, def, nil, nil, boom)
	if err := e.Execute(context.Background(), "exec-1"); err != nil {
		t.Fatal(err)
	}
	if got := store.execStatus(); got != model.StatusFailed {
		t.Fatalf("执行状态 = %s, want failed", got)
	}
	if got := store.stepStatus("b"); got != model.StatusSkipped {
		t.Fatalf("b = %s, want skipped", got)
	}
	if got := store.stepStatus("c"); got != model.StatusSuccess {
		t.Fatalf("always 的 c = %s, want success", got)
	}
	if !store.hasEvent(events.TypeStepSkipped) {
		t.Fatal("缺少跳过事件")
	}
}

func TestExecuteRetryThenSuccess(t *testing.T) {
	var calls int
	var mu sync.Mutex
	flaky := testPlugin{name: "flaky", fn: func(context.Context, map[string]any) (map[string]any, error) {
		mu.Lock()
		defer mu.Unlock()
		calls++
		if calls < 3 {
			return nil, errors.New("临时失败")
		}
		return map[string]any{"ok": true}, nil
	}}
	def := defOf(stageOf("s", model.Step{Key: "a", Name: "a", Plugin: "flaky", Retries: 2}))
	e, store := newTestEngine(t, def, nil, nil, flaky)
	if err := e.Execute(context.Background(), "exec-1"); err != nil {
		t.Fatal(err)
	}
	if store.execStatus() != model.StatusSuccess || store.stepStatus("a") != model.StatusSuccess {
		t.Fatalf("重试后应成功: exec=%s step=%s", store.execStatus(), store.stepStatus("a"))
	}
	mu.Lock()
	defer mu.Unlock()
	if calls != 3 {
		t.Fatalf("调用次数 = %d, want 3", calls)
	}
	store.mu.Lock()
	attempts := store.steps["a"].Attempts
	store.mu.Unlock()
	if attempts != 3 {
		t.Fatalf("记录尝试次数 = %d, want 3", attempts)
	}
	if !store.hasEvent(events.TypeStepRetrying) {
		t.Fatal("缺少重试事件")
	}
}

func TestExecuteApprovalGate(t *testing.T) {
	def := defOf(stageOf("s", model.Step{Key: "gate", Name: "人工确认", Plugin: "echo", Approval: true}))
	e, store := newTestEngine(t, def, nil, nil)

	if err := e.Execute(context.Background(), "exec-1"); err != nil {
		t.Fatal(err)
	}
	if store.execStatus() != model.StatusWaitingApproval {
		t.Fatalf("首次执行应等待审批，实际 %s", store.execStatus())
	}
	store.mu.Lock()
	approval := store.approvals["gate"]
	store.mu.Unlock()
	if approval == nil || approval.Status != model.ApprovalPending {
		t.Fatalf("审批记录 = %+v", approval)
	}
	if store.stepStatus("gate") != model.StatusWaitingApproval {
		t.Fatalf("步骤状态 = %s", store.stepStatus("gate"))
	}
	if !store.hasEvent(events.TypeApprovalRequested) {
		t.Fatal("缺少审批请求事件")
	}

	// 模拟审批通过后重新入队。
	store.mu.Lock()
	store.approvals["gate"].Status = model.ApprovalApproved
	store.mu.Unlock()
	if err := e.Execute(context.Background(), "exec-1"); err != nil {
		t.Fatal(err)
	}
	if store.execStatus() != model.StatusSuccess {
		t.Fatalf("审批通过后应成功，实际 %s", store.execStatus())
	}
	if store.stepStatus("gate") != model.StatusSuccess {
		t.Fatalf("步骤状态 = %s", store.stepStatus("gate"))
	}
}

func TestExecuteApprovalRejected(t *testing.T) {
	def := defOf(stageOf("s", model.Step{Key: "gate", Name: "人工确认", Plugin: "echo", Approval: true}))
	e, store := newTestEngine(t, def, nil, nil)
	if err := e.Execute(context.Background(), "exec-1"); err != nil {
		t.Fatal(err)
	}
	store.mu.Lock()
	store.approvals["gate"].Status = model.ApprovalRejected
	store.approvals["gate"].Comment = "版本不符合要求"
	store.mu.Unlock()

	if err := e.Execute(context.Background(), "exec-1"); err != nil {
		t.Fatal(err)
	}
	if store.execStatus() != model.StatusFailed {
		t.Fatalf("驳回后执行应失败，实际 %s", store.execStatus())
	}
	store.mu.Lock()
	errText := store.steps["gate"].Error
	store.mu.Unlock()
	if errText == "" {
		t.Fatal("步骤应记录驳回原因")
	}
}

func TestExecuteCanceledByFlag(t *testing.T) {
	def := defOf(stageOf("s", stepOf("a")))
	e, store := newTestEngine(t, def, nil, nil)
	store.mu.Lock()
	store.ex.CancelRequested = true
	store.mu.Unlock()

	if err := e.Execute(context.Background(), "exec-1"); err != nil {
		t.Fatal(err)
	}
	if store.execStatus() != model.StatusCanceled {
		t.Fatalf("执行状态 = %s, want canceled", store.execStatus())
	}
	if store.stepStatus("a") != model.StatusCanceled {
		t.Fatalf("未开始步骤应取消，实际 %s", store.stepStatus("a"))
	}
}

func TestExecuteStepTimeout(t *testing.T) {
	slow := testPlugin{name: "slow", fn: func(ctx context.Context, _ map[string]any) (map[string]any, error) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(3 * time.Second):
			return nil, nil
		}
	}}
	def := defOf(stageOf("s", model.Step{Key: "a", Name: "a", Plugin: "slow", TimeoutSec: 1}))
	e, store := newTestEngine(t, def, nil, nil, slow)

	start := time.Now()
	if err := e.Execute(context.Background(), "exec-1"); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("超时控制未生效，耗时 %v", elapsed)
	}
	if store.stepStatus("a") != model.StatusTimeout {
		t.Fatalf("步骤状态 = %s, want timeout", store.stepStatus("a"))
	}
	if store.execStatus() != model.StatusTimeout {
		t.Fatalf("执行状态 = %s, want timeout", store.execStatus())
	}
}

func TestExecuteConditionSkipsByVariable(t *testing.T) {
	def := defOf(stageOf("s",
		model.Step{Key: "prod", Name: "prod", Plugin: "echo", Condition: "vars.env == 'prod'"},
	))
	e, store := newTestEngine(t, def, map[string]string{"env": "dev"}, nil)
	if err := e.Execute(context.Background(), "exec-1"); err != nil {
		t.Fatal(err)
	}
	if store.stepStatus("prod") != model.StatusSkipped {
		t.Fatalf("步骤状态 = %s, want skipped", store.stepStatus("prod"))
	}
	if store.execStatus() != model.StatusSuccess {
		t.Fatalf("执行状态 = %s, want success", store.execStatus())
	}
}

func TestExecuteRedactsSecretOutput(t *testing.T) {
	leaky := testPlugin{name: "leaky", fn: func(context.Context, map[string]any) (map[string]any, error) {
		return map[string]any{"echo": "token=supersecret-value"}, nil
	}}
	def := defOf(stageOf("s", model.Step{Key: "a", Name: "a", Plugin: "leaky"}))
	e, store := newTestEngine(t, def, map[string]string{"token": "supersecret-value"}, map[string]string{"token": "supersecret-value"}, leaky)
	if err := e.Execute(context.Background(), "exec-1"); err != nil {
		t.Fatal(err)
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	got, _ := store.steps["a"].Output["echo"].(string)
	if got != "token=***" {
		t.Fatalf("输出未脱敏: %q", got)
	}
}

func TestRecoverInterruptedMarksFailed(t *testing.T) {
	def := defOf(stageOf("s", stepOf("a"), stepOf("b", "a")))
	store := newMemStore(def, nil, nil)
	store.ex.Status = model.StatusRunning
	store.steps["a"].Status = model.StatusRunning
	ctx := context.Background()

	status, err := RecoverInterrupted(ctx, store, "exec-1")
	if err != nil {
		t.Fatal(err)
	}
	if status != model.StatusFailed {
		t.Fatalf("恢复状态 = %s, want failed", status)
	}
	if store.execStatus() != model.StatusFailed || store.stepStatus("a") != model.StatusFailed {
		t.Fatalf("在途步骤应标记失败: exec=%s step=%s", store.execStatus(), store.stepStatus("a"))
	}
	if store.stepStatus("b") != model.StatusCanceled {
		t.Fatalf("未开始步骤应取消，实际 %s", store.stepStatus("b"))
	}
	if !store.hasEvent(events.TypeExecutionRecovered) {
		t.Fatal("缺少恢复事件")
	}
}

func TestRecoverInterruptedKeepsTerminalExecution(t *testing.T) {
	def := defOf(stageOf("s", stepOf("a")))
	store := newMemStore(def, nil, nil)
	store.ex.Status = model.StatusSuccess
	status, err := RecoverInterrupted(context.Background(), store, "exec-1")
	if err != nil {
		t.Fatal(err)
	}
	if status != model.StatusSuccess {
		t.Fatalf("终态执行不应被改写，得到 %s", status)
	}
}

func TestExecuteCancelWhileStepRunning(t *testing.T) {
	block := testPlugin{name: "block", fn: func(ctx context.Context, _ map[string]any) (map[string]any, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	def := defOf(stageOf("s", model.Step{Key: "a", Name: "a", Plugin: "block"}))
	e, store := newTestEngine(t, def, nil, nil, block)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- e.Execute(ctx, "exec-1") }()

	deadline := time.Now().Add(2 * time.Second)
	for store.stepStatus("a") != model.StatusRunning {
		if time.Now().After(deadline) {
			t.Fatal("步骤没有进入 running")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("取消后引擎不应返回基础设施错误: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("取消后引擎没有退出")
	}

	// 取消后仍必须把终态写回：否则执行会永久停在 running，
	// 前端一直转圈，任务队列也不知道这次执行已经结束。
	if got := store.execStatus(); got != model.StatusCanceled {
		t.Fatalf("执行状态 = %s, want canceled", got)
	}
	if got := store.stepStatus("a"); got != model.StatusCanceled {
		t.Fatalf("步骤状态 = %s, want canceled", got)
	}
}

// ── 取消收敛：排队态没有引擎调度，必须靠 CancelExecution 主动收敛 ──

// TestCancelExecutionConvergesQueued 复现并锁定「排队取消竞态」：
// 任务还在 queued 时取消，dispatcher 领取后会短路而不调用引擎，
// 若只打 cancel_requested 标记，执行会永久停在 queued。
func TestCancelExecutionConvergesQueued(t *testing.T) {
	def := defOf(stageOf("s", stepOf("a"), stepOf("b", "a")))
	store := newMemStore(def, nil, nil)
	store.ex.Status = model.StatusQueued
	store.ex.CancelRequested = true // Service 已落标记，但引擎不会被调度

	status, err := CancelExecution(context.Background(), store, "exec-1")
	if err != nil {
		t.Fatal(err)
	}
	if status != model.StatusCanceled || store.execStatus() != model.StatusCanceled {
		t.Fatalf("排队执行收敛 = %s/%s, want canceled", status, store.execStatus())
	}
	if store.stepStatus("a") != model.StatusCanceled || store.stepStatus("b") != model.StatusCanceled {
		t.Fatalf("步骤未收敛: a=%s b=%s", store.stepStatus("a"), store.stepStatus("b"))
	}
	if !store.hasEvent(events.TypeExecutionCanceled) {
		t.Fatal("缺少 execution.canceled 事件")
	}
	if store.ex.FinishedAt == "" {
		t.Fatal("收敛后缺少 finished_at")
	}
}

// TestCancelExecutionConvergesWaitingApproval 覆盖审批等待态取消：
// 该状态没有活动任务，引擎不会被调度，同样必须主动收敛。
func TestCancelExecutionConvergesWaitingApproval(t *testing.T) {
	def := defOf(stageOf("s", stepOf("gate")))
	store := newMemStore(def, nil, nil)
	store.ex.Status = model.StatusWaitingApproval
	store.steps["gate"].Status = model.StatusWaitingApproval
	store.ex.CancelRequested = true

	if _, err := CancelExecution(context.Background(), store, "exec-1"); err != nil {
		t.Fatal(err)
	}
	if store.execStatus() != model.StatusCanceled {
		t.Fatalf("审批等待执行收敛 = %s, want canceled", store.execStatus())
	}
	if store.stepStatus("gate") != model.StatusCanceled {
		t.Fatalf("挂起步骤 = %s, want canceled", store.stepStatus("gate"))
	}
}

// TestCancelExecutionConvergesRunning 覆盖运行中取消：与引擎自身的收敛路径幂等。
func TestCancelExecutionConvergesRunning(t *testing.T) {
	def := defOf(stageOf("s", stepOf("a"), stepOf("b", "a")))
	store := newMemStore(def, nil, nil)
	store.ex.Status = model.StatusRunning
	store.steps["a"].Status = model.StatusSuccess // 已完成的步骤保持事实
	store.steps["b"].Status = model.StatusRunning

	if _, err := CancelExecution(context.Background(), store, "exec-1"); err != nil {
		t.Fatal(err)
	}
	if store.execStatus() != model.StatusCanceled {
		t.Fatalf("执行状态 = %s, want canceled", store.execStatus())
	}
	if store.stepStatus("a") != model.StatusSuccess {
		t.Fatalf("已完成步骤不应被改写: %s", store.stepStatus("a"))
	}
	if store.stepStatus("b") != model.StatusCanceled {
		t.Fatalf("在途步骤 = %s, want canceled", store.stepStatus("b"))
	}
}

// TestCancelExecutionIdempotent 终态不再改写，保证重复取消/引擎并发收敛安全。
func TestCancelExecutionIdempotent(t *testing.T) {
	def := defOf(stageOf("s", stepOf("a")))
	store := newMemStore(def, nil, nil)
	store.ex.Status = model.StatusSuccess
	store.steps["a"].Status = model.StatusSuccess

	status, err := CancelExecution(context.Background(), store, "exec-1")
	if err != nil {
		t.Fatal(err)
	}
	if status != model.StatusSuccess || store.execStatus() != model.StatusSuccess {
		t.Fatalf("终态被改写: %s/%s", status, store.execStatus())
	}
	if store.hasEvent(events.TypeExecutionCanceled) {
		t.Fatal("终态执行不应追加 canceled 事件")
	}
}
