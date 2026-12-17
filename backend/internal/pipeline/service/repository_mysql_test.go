package service

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"github.com/pcxx/ops-platform/internal/httpapi"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pcxx/ops-platform/internal/cryptox"
	"github.com/pcxx/ops-platform/internal/identity"
	"github.com/pcxx/ops-platform/internal/jobs"
	"github.com/pcxx/ops-platform/internal/pipeline/engine"
	pipelineevents "github.com/pcxx/ops-platform/internal/pipeline/events"
	"github.com/pcxx/ops-platform/internal/pipeline/model"
	"github.com/pcxx/ops-platform/internal/pipeline/plugins"
	"github.com/pcxx/ops-platform/internal/pipeline/plugins/builtin"
	"github.com/pcxx/ops-platform/internal/pipeline/runner"
	"github.com/pcxx/ops-platform/internal/store"
)

// TestMySQLPipelineLifecycle 需要一份已执行 init.sql 的独立 MySQL。
// 只验证 SQL 与事务编排，不替代隔离集群验收。
func TestMySQLPipelineLifecycle(t *testing.T) {
	dsn := os.Getenv("PHASE2_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("requires isolated MySQL with schema v19")
	}
	ctx := context.Background()
	db, err := store.Open(ctx, dsn, "/nonexistent-migrations")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	cipher, err := cryptox.New([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	pub := pipelineevents.NewPublisher(db)
	repo := NewRepository(db, pub, cipher)
	jobsRepo := jobs.NewRepository(db)

	reg := plugins.NewRegistry()
	if err := builtin.Register(reg); err != nil {
		t.Fatal(err)
	}
	mgr := plugins.NewManager(reg, 5*time.Second, slog.Default())
	svc := NewService(repo, jobsRepo, mgr, nil, slog.Default())
	actor := identity.User{ID: "u-test", Name: "测试员", Role: identity.RoleOperator}

	def := model.Definition{Stages: []model.Stage{
		{Key: "build", Name: "构建", Steps: []model.Step{
			{Key: "compile", Name: "编译", Plugin: "echo", Input: map[string]any{"message": "compiled"}},
		}},
		{Key: "release", Name: "发布", Steps: []model.Step{
			{Key: "gate", Name: "人工确认", Approval: true},
			{Key: "ship", Name: "发布", Plugin: "echo", Needs: []string{"gate"}},
		}},
	}}
	detail, err := svc.Create(ctx, PipelineInput{Name: "phase2-" + time.Now().Format("150405.000000"), Definition: def, Note: "集成测试"}, actor)
	if err != nil {
		t.Fatal(err)
	}
	pipelineID := detail.ID
	defer func() {
		if err := svc.Delete(context.Background(), pipelineID, actor); err != nil {
			t.Logf("cleanup failed: %v", err)
		}
	}()

	if detail.LatestVersion != 1 || detail.Definition.Version != 1 {
		t.Fatalf("创建后版本 = %d/%d", detail.LatestVersion, detail.Definition.Version)
	}

	t.Run("Scoped webhook token rotation and permissions", func(t *testing.T) {
		if err := repo.EnsureWebhookSchema(ctx); err != nil {
			t.Fatal(err)
		}
		h := NewHandler(svc)
		request := func(role identity.Role, method string) *httptest.ResponseRecorder {
			r := httptest.NewRequest(method, "/"+pipelineID+"/gitlab", strings.NewReader(`{"project":"42","ref":"main","enabled":true,"rotate":true}`))
			r = r.WithContext(httpapi.WithUser(ctx, identity.User{Role: role, Name: "fixture"}))
			w := httptest.NewRecorder()
			h.Routes().ServeHTTP(w, r)
			return w
		}
		if w := request(identity.RoleViewer, "PUT"); w.Code != 403 {
			t.Fatalf("viewer: %d", w.Code)
		}
		var prev string
		for i := 0; i < 2; i++ {
			w := request(identity.RoleAdmin, "PUT")
			var cfg hookConfig
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &cfg) != nil || cfg.Token == "" || cfg.Token == prev {
				t.Fatalf("rotate: %d", w.Code)
			}
			prev = cfg.Token
			if w = request(identity.RoleAdmin, "GET"); w.Code != 200 || strings.Contains(w.Body.String(), prev) {
				t.Fatal("stored token disclosed")
			}
		}
	})
	t.Run("GitLab delivery is atomic and idempotent", func(t *testing.T) {
		handler := NewHandler(svc).GitLabWebhook("test-only", "42", pipelineID, "main")
		call := func(secret, delivery, ref string) *httptest.ResponseRecorder {
			r := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/gitlab", strings.NewReader(`{"object_kind":"push","project":{"id":42},"after":"1111111111111111111111111111111111111111","ref":"refs/heads/`+ref+`"}`))
			r.Header.Set("X-Gitlab-Token", secret)
			r.Header.Set("Idempotency-Key", delivery)
			w := httptest.NewRecorder()
			handler(w, r)
			return w
		}
		if got := call("incorrect", "invalid", "main").Code; got != 401 {
			t.Fatalf("invalid secret returned %d", got)
		}
		if got := call("test-only", "ignored", "other").Code; got != 204 {
			t.Fatalf("filtered branch returned %d", got)
		}
		delivery := pipelineID
		var responses [2]*httptest.ResponseRecorder
		var wg sync.WaitGroup
		for i := range responses {
			wg.Add(1)
			go func(i int) { defer wg.Done(); responses[i] = call("test-only", delivery, "main") }(i)
		}
		wg.Wait()
		if responses[0].Code+responses[1].Code != 402 || responses[0].Body.String() != responses[1].Body.String() {
			t.Fatalf("concurrent responses: %d %s / %d %s", responses[0].Code, responses[0].Body, responses[1].Code, responses[1].Body)
		}
		var id string
		if err := db.QueryRowContext(ctx, "SELECT execution_id FROM pipeline_gitlab_deliveries WHERE project_id=42 AND delivery_id=?", delivery).Scan(&id); err != nil {
			t.Fatal(err)
		}
		defer db.ExecContext(ctx, "DELETE FROM pipeline_gitlab_deliveries WHERE project_id=42 AND delivery_id=?", delivery)
		defer db.ExecContext(ctx, "DELETE FROM jobs WHERE ref_id=?", id)
		defer db.ExecContext(ctx, "DELETE FROM pipeline_executions WHERE id=?", id)
	})
	ex, err := svc.Run(ctx, pipelineID, RunInput{}, actor)
	if err != nil {
		t.Fatal(err)
	}

	engine := newEngine(t, repo, mgr, pub)
	runJob(t, ctx, jobsRepo, engine, ex.ID)
	assertExecutionStatus(t, svc, ex.ID, model.StatusWaitingApproval)

	if err := svc.Approve(ctx, ex.ID, "gate", identity.User{ID: actor.ID, Name: "renamed", Role: identity.RoleApprover}, "self"); err == nil {
		t.Fatal("self approval allowed")
	}
	// 审批通过 → 同一事务内重新投递任务。
	if err := svc.Approve(ctx, ex.ID, "gate", identity.User{ID: "u-appr", Name: "审批人", Role: identity.RoleApprover}, "同意发布"); err != nil {
		t.Fatal(err)
	}
	runJob(t, ctx, jobsRepo, engine, ex.ID)

	view, err := svc.Execution(ctx, ex.ID)
	if err != nil {
		t.Fatal(err)
	}
	if view.Status != model.StatusSuccess {
		t.Fatalf("执行状态 = %s (%s)", view.Status, view.Error)
	}
	if len(view.Steps) != 3 {
		t.Fatalf("步骤数 = %d, want 3", len(view.Steps))
	}
	for _, step := range view.Steps {
		if step.Status != model.StatusSuccess {
			t.Fatalf("步骤 %s = %s", step.StepKey, step.Status)
		}
	}
	if len(view.Approvals) != 1 || view.Approvals[0].Status != model.ApprovalApproved {
		t.Fatalf("审批记录 = %+v", view.Approvals)
	}
	if len(view.Stages) != 2 || view.Stages[1].Status != model.StatusSuccess {
		t.Fatalf("阶段状态 = %+v", view.Stages)
	}

	evs, err := svc.Events(ctx, ex.ID, 0, 500)
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) < 8 {
		t.Fatalf("事件数 = %d，过少", len(evs))
	}
	var ordered int64
	for _, ev := range evs {
		if ev.ID <= ordered {
			t.Fatalf("事件 ID 非递增: %d after %d", ev.ID, ordered)
		}
		ordered = ev.ID
	}

	t.Run("cross-replica SSE and filtered export", func(t *testing.T) {
		otherDB, err := store.Open(ctx, dsn, "/nonexistent-migrations")
		if err != nil {
			t.Fatal(err)
		}
		defer otherDB.Close()
		writer := pipelineevents.NewPublisher(otherDB)
		err = otherDB.Tx(ctx, func(tx *sql.Tx) error {
			for i := 0; i < 502; i++ {
				if _, err := pipelineevents.Append(ctx, tx, &pipelineevents.Event{ExecutionID: ex.ID, Type: pipelineevents.TypeStepLog, StepKey: "compile", Message: fmt.Sprintf("history-%d", i), CreatedAt: "fixture"}); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		router := NewHandler(svc).ExecutionRoutes()
		server := httptest.NewServer(router)
		defer server.Close()
		streamCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(streamCtx, http.MethodGet, server.URL+"/"+ex.ID+"/stream", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Last-Event-ID", strconv.FormatInt(ordered, 10))
		res, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != 200 {
			t.Fatalf("SSE status=%d", res.StatusCode)
		}
		scanner := bufio.NewScanner(res.Body)
		last := ordered
		for i := 0; i < 503; i++ {
			var message string
			for scanner.Scan() {
				line := scanner.Text()
				if raw, ok := strings.CutPrefix(line, "id: "); ok {
					id, err := strconv.ParseInt(raw, 10, 64)
					if err != nil || id <= last {
						t.Fatalf("cursor %q after %d: %v", raw, last, err)
					}
					last = id
				}
				if strings.HasPrefix(line, "data: ") {
					message = line
					break
				}
			}
			want := fmt.Sprintf("history-%d", i)
			if i == 502 {
				want = "remote-live"
			}
			if !strings.Contains(message, `"message":"`+want+`"`) {
				t.Fatalf("event %d: %s (%v)", i, message, scanner.Err())
			}
			if i == 501 {
				writer.Publish(ctx, pipelineevents.Event{ExecutionID: ex.ID, Type: pipelineevents.TypeStepLog, StepKey: "ship", Message: "remote-live"})
			}
		}
		cancel()
		out := httptest.NewRecorder()
		router.ServeHTTP(out, httptest.NewRequest(http.MethodGet, "/"+ex.ID+"/logs?step=compile", nil))
		if out.Code != 200 || strings.Count(out.Body.String(), "history-") != 502 || strings.Contains(out.Body.String(), "remote-live") {
			t.Fatalf("incomplete or unfiltered export: status=%d", out.Code)
		}
	})

	// 版本不可变：再更新一次定义，旧执行仍按 v1 回放。
	updated, err := svc.Update(ctx, pipelineID, PipelineInput{Name: detail.Name, Definition: def, Note: "v2"}, actor)
	if err != nil {
		t.Fatal(err)
	}
	if updated.LatestVersion != 2 {
		t.Fatalf("更新后版本 = %d, want 2", updated.LatestVersion)
	}
	old, err := svc.Execution(ctx, ex.ID)
	if err != nil {
		t.Fatal(err)
	}
	if old.Version != 1 {
		t.Fatalf("历史执行版本被改写为 %d", old.Version)
	}

	// 密钥变量：保存后再次全量提交（前端回传空值）必须保留原值。
	if _, err := svc.SetVariables(ctx, pipelineID, []model.Variable{
		{Key: "token", Value: "s3cret-value", Secret: true},
	}, actor); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetVariables(ctx, pipelineID, []model.Variable{
		{Key: "token", Secret: true},
		{Key: "env", Value: "dev"},
	}, actor); err != nil {
		t.Fatal(err)
	}
	values, secretKeys, err := repo.LoadVariables(ctx, pipelineID)
	if err != nil {
		t.Fatal(err)
	}
	if !secretKeys["token"] || values["token"] != "s3cret-value" {
		t.Fatalf("密钥变量被意外清空: %q (secret=%v)", values["token"], secretKeys["token"])
	}
	masked, err := svc.Get(ctx, pipelineID)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range masked.Variables {
		if v.Key == "token" && (v.Value != "" || !v.HasValue) {
			t.Fatalf("接口不应返回密钥明文: %+v", v)
		}
	}

	// 驳回路径：不投递任务，执行与步骤必须收敛为终态。
	rejected, err := svc.Run(ctx, pipelineID, RunInput{Trigger: "api"}, actor)
	if err != nil {
		t.Fatal(err)
	}
	runJob(t, ctx, jobsRepo, engine, rejected.ID)
	assertExecutionStatus(t, svc, rejected.ID, model.StatusWaitingApproval)
	if err := svc.Reject(ctx, rejected.ID, "gate", identity.User{ID: "u-appr", Name: "审批人", Role: identity.RoleApprover}, "版本不符合要求"); err != nil {
		t.Fatal(err)
	}
	rejectedView, err := svc.Execution(ctx, rejected.ID)
	if err != nil {
		t.Fatal(err)
	}
	if rejectedView.Status != model.StatusFailed {
		t.Fatalf("驳回后执行状态 = %s", rejectedView.Status)
	}
	for _, step := range rejectedView.Steps {
		if step.StepKey == "gate" && step.Status != model.StatusFailed {
			t.Fatalf("审批步骤状态 = %s", step.Status)
		}
		if step.StepKey == "ship" && step.Status != model.StatusCanceled {
			t.Fatalf("未执行步骤状态 = %s", step.Status)
		}
	}
}

func newEngine(t *testing.T, repo *Repository, mgr *plugins.Manager, pub *pipelineevents.Publisher) *engine.Engine {
	t.Helper()
	return engine.New(repo, mgr, pub, slog.Default())
}

func runJob(t *testing.T, ctx context.Context, jobsRepo *jobs.Repository, eng *engine.Engine, executionID string) {
	t.Helper()
	job, err := jobsRepo.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if job == nil {
		t.Fatal("没有可领取的流水线任务")
	}
	if job.Kind != jobs.KindPipeline || job.RefID != executionID {
		t.Fatalf("领取到错误任务: %+v", job)
	}
	r := runner.New(eng, nil, slog.Default())
	// Runner 只需要 Store 做恢复；这里走引擎执行路径。
	if err := r.Handle(ctx, *job); err != nil {
		_ = jobsRepo.MarkFailed(ctx, job.ID, err.Error())
		t.Fatal(err)
	}
	if err := jobsRepo.MarkSucceeded(ctx, job.ID); err != nil {
		t.Fatal(err)
	}
}

func assertExecutionStatus(t *testing.T, svc *Service, executionID string, want model.Status) {
	t.Helper()
	view, err := svc.Execution(context.Background(), executionID)
	if err != nil {
		t.Fatal(err)
	}
	if view.Status != want {
		t.Fatalf("执行状态 = %s (%s), want %s", view.Status, view.Error, want)
	}
}
