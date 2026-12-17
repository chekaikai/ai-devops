package service

import (
	"context"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pcxx/ops-platform/internal/cryptox"
	"github.com/pcxx/ops-platform/internal/identity"
	"github.com/pcxx/ops-platform/internal/jobs"
	"github.com/pcxx/ops-platform/internal/pipeline/events"
	"github.com/pcxx/ops-platform/internal/pipeline/model"
	"github.com/pcxx/ops-platform/internal/pipeline/plugins"
	"github.com/pcxx/ops-platform/internal/store"
)

type fakeSourceReader struct {
	content string
	commit  string
	branch  string
	err     error
	reads   int
}

func (f *fakeSourceReader) ReadFile(ctx context.Context, serviceID, branch, path string) ([]byte, string, error) {
	f.reads++
	if f.err != nil {
		return nil, "", f.err
	}
	return []byte(f.content), f.commit, nil
}

func (f *fakeSourceReader) DefaultBranch(ctx context.Context, serviceID string) (string, error) {
	if f.branch == "" {
		return "main", nil
	}
	return f.branch, nil
}

func TestApplySourceDefaults(t *testing.T) {
	p := &model.Pipeline{}
	if err := applySource(p, &SourceInput{ServiceID: "svc-1"}); err != nil {
		t.Fatalf("applySource() error = %v", err)
	}
	if p.SourceType != model.SourceGit || p.SourcePath != ".ops-pipeline.yaml" {
		t.Fatalf("默认值不正确: %+v", p)
	}
	if len(p.WebhookToken) != 48 {
		t.Fatalf("WebhookToken 长度 = %d，期望 48", len(p.WebhookToken))
	}
	token := p.WebhookToken
	if err := applySource(p, &SourceInput{ServiceID: "svc-2", Branch: "dev", Path: "ci/deploy.yaml"}); err != nil {
		t.Fatalf("二次绑定失败: %v", err)
	}
	if p.WebhookToken != token {
		t.Fatal("更新绑定不应改变已生成的 WebhookToken")
	}
	if p.SourceBranch != "dev" || p.SourcePath != "ci/deploy.yaml" {
		t.Fatalf("绑定字段未更新: %+v", p)
	}
}

func TestApplySourceRejectsBadInput(t *testing.T) {
	cases := []SourceInput{
		{},
		{ServiceID: "svc", Branch: "-x"},
		{ServiceID: "svc", Branch: "a b"},
		{ServiceID: "svc", Path: "/etc/passwd"},
		{ServiceID: "svc", Path: "../secret.yaml"},
	}
	for _, tc := range cases {
		if err := applySource(&model.Pipeline{}, &tc); err == nil {
			t.Errorf("applySource(%+v) 应被拒绝", tc)
		}
	}
}

func TestValidateSourcePath(t *testing.T) {
	got, err := validateSourcePath("./ci/../.ops-pipeline.yaml")
	if err != nil || got != ".ops-pipeline.yaml" {
		t.Fatalf("validateSourcePath() = %q, %v", got, err)
	}
	got, err = validateSourcePath("")
	if err != nil || got != ".ops-pipeline.yaml" {
		t.Fatalf("空路径应回落到默认文件: %q, %v", got, err)
	}
}

func TestTokenMatches(t *testing.T) {
	token, err := newWebhookToken()
	if err != nil {
		t.Fatal(err)
	}
	if !tokenMatches(token, token) {
		t.Fatal("相同密钥应匹配")
	}
	if tokenMatches(token, token+"x") || tokenMatches("", "") || tokenMatches(token, "") {
		t.Fatal("不同或空密钥不应匹配")
	}
}

func TestResolveBranchFallsBackToDefault(t *testing.T) {
	svc := &Service{source: &fakeSourceReader{branch: "trunk"}}
	branch, err := svc.resolveBranch(context.Background(), "svc-1", " ")
	if err != nil || branch != "trunk" {
		t.Fatalf("resolveBranch() = %q, %v", branch, err)
	}
	if _, err := svc.resolveBranch(context.Background(), "svc-1", "bad branch"); err == nil {
		t.Fatal("含空格的分支名应被拒绝")
	}
}

func TestDefinitionEqualsIgnoresVersion(t *testing.T) {
	a := model.Definition{Version: 1, Stages: []model.Stage{{Key: "s", Name: "s", Steps: []model.Step{{Key: "a", Name: "a", Plugin: "echo", Input: map[string]any{"message": "hi"}}}}}}
	b := model.Definition{Version: 7, Stages: []model.Stage{{Key: "s", Name: "s", Steps: []model.Step{{Key: "a", Name: "a", Plugin: "echo", Input: map[string]any{"message": "hi"}}}}}}
	if !definitionEquals(a, b) {
		t.Fatal("仅版本号不同应视为同一份定义")
	}
	b.Stages[0].Steps[0].Input = map[string]any{"message": "bye"}
	if definitionEquals(a, b) {
		t.Fatal("步骤输入变化应视为不同定义")
	}
}

// TestMySQLPipelineAsCode 需要一份已执行 init.sql 的独立 MySQL（schema v21）。
func TestMySQLPipelineAsCode(t *testing.T) {
	dsn := os.Getenv("PHASE2_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("requires isolated MySQL with schema v21")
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
	repo := NewRepository(db, events.NewPublisher(db), cipher)
	jobsRepo := jobs.NewRepository(db)

	reg := plugins.NewRegistry()
	if err := reg.Register(stubPlugin{}); err != nil {
		t.Fatal(err)
	}
	mgr := plugins.NewManager(reg, 5*time.Second, slog.Default())
	svc := NewService(repo, jobsRepo, mgr, nil, slog.Default())
	reader := &fakeSourceReader{}
	svc.SetSourceReader(reader)
	actor := identity.User{ID: "u-test", Name: "测试员", Role: identity.RoleOperator}

	yamlV1 := `name: as-code-` + time.Now().Format("150405.000000") + `
variables:
  ENV: test
stages:
  - name: build
    steps:
      - key: hello
        uses: echo
        with:
          message: "hello ${{ vars.ENV }}"
`
	reader.content, reader.commit = yamlV1, "1111111111111111111111111111111111111111"
	detail, err := svc.ImportFromGit(ctx, ImportInput{ServiceID: "svc-1", Branch: "main"}, actor)
	if err != nil {
		t.Fatalf("ImportFromGit() error = %v", err)
	}
	pipelineID := detail.ID
	defer func() {
		if err := svc.Delete(context.Background(), pipelineID, actor); err != nil {
			t.Logf("cleanup failed: %v", err)
		}
	}()
	if detail.SourceType != model.SourceGit || detail.SourceBranch != "main" || detail.SourceCommit == "" {
		t.Fatalf("导入后绑定信息不完整: %+v", detail.Pipeline)
	}
	if detail.YAML != yamlV1 || detail.WebhookToken == "" || detail.WebhookPath != "/api/v1/webhooks/git/"+pipelineID {
		t.Fatalf("导入后详情不完整: yaml=%q token=%q path=%q", detail.YAML, detail.WebhookToken, detail.WebhookPath)

	}

	// 同一份内容、新的提交：不产生新版本，只更新同步提交。
	reader.commit = "2222222222222222222222222222222222222222"
	detail, err = svc.SyncFromGit(ctx, pipelineID, actor)
	if err != nil {
		t.Fatalf("SyncFromGit() error = %v", err)
	}
	if detail.LatestVersion != 1 || detail.SourceCommit != reader.commit {
		t.Fatalf("无变更同步后 version=%d commit=%s", detail.LatestVersion, detail.SourceCommit)
	}

	// 内容变化：追加新版本。
	yamlV2 := strings.Replace(yamlV1, "ENV: test", "ENV: staging", 1)
	reader.content, reader.commit = yamlV2, "3333333333333333333333333333333333333333"
	detail, err = svc.SyncFromGit(ctx, pipelineID, actor)
	if err != nil {
		t.Fatalf("SyncFromGit() 变更 error = %v", err)
	}
	if detail.LatestVersion != 2 || detail.YAML != yamlV2 || detail.Definition.Variables["ENV"] != "staging" {
		t.Fatalf("同步变更后未生成 v2: version=%d yaml=%q", detail.LatestVersion, detail.YAML)
	}

	// 非法 YAML：同步失败且不产生新版本。
	reader.content, reader.commit = "stages: [", "4444444444444444444444444444444444444444"
	if _, err := svc.SyncFromGit(ctx, pipelineID, actor); err == nil {
		t.Fatal("非法 YAML 的同步应失败")
	}
	if d, err := svc.Get(ctx, pipelineID); err != nil || d.LatestVersion != 2 {
		t.Fatalf("失败的同步不应生成新版本: version=%d err=%v", d.LatestVersion, err)
	}

	// Webhook：错误密钥拒绝；非绑定分支忽略；正确推送触发执行且同一 commit 幂等。
	if _, err := svc.HandleGitPush(ctx, pipelineID, "wrong", "main", "5555555555555555555555555555555555555555"); err == nil {
		t.Fatal("错误密钥应被拒绝")
	}
	out, err := svc.HandleGitPush(ctx, pipelineID, detail.WebhookToken, "feature/x", "5555555555555555555555555555555555555555")
	if err != nil || !out.Ignored {
		t.Fatalf("非绑定分支应忽略: %+v %v", out, err)
	}
	yamlV3 := strings.Replace(yamlV2, "ENV: staging", "ENV: prod", 1)
	reader.content, reader.commit = yamlV3, "5555555555555555555555555555555555555555"
	out, err = svc.HandleGitPush(ctx, pipelineID, detail.WebhookToken, "main", reader.commit)
	if err != nil {
		t.Fatalf("HandleGitPush() error = %v", err)
	}
	if out.Ignored || out.Duplicate || out.ExecutionID == "" || !out.Synced || out.Version != 3 {
		t.Fatalf("推送触发结果不符合预期: %+v", out)
	}
	dup, err := svc.HandleGitPush(ctx, pipelineID, detail.WebhookToken, "main", reader.commit)
	if err != nil || !dup.Duplicate || dup.ExecutionID != out.ExecutionID {
		t.Fatalf("同 commit 再次推送应幂等: %+v %v", dup, err)
	}
	exs, err := svc.Executions(ctx, pipelineID, 10)
	if err != nil || len(exs) < 1 {
		t.Fatalf("应产生执行记录: %v %v", exs, err)
	}
	// 队列没有常驻 Worker 消费这次执行：先取消收敛，再清掉测试投递的任务，避免影响同库其它用例。
	if err := svc.Cancel(ctx, out.ExecutionID, actor); err != nil {
		t.Logf("cancel created execution failed: %v", err)
	}
	if _, err := db.ExecContext(ctx, "DELETE FROM jobs WHERE kind = 'pipeline' AND ref_id = ?", out.ExecutionID); err != nil {
		t.Logf("cleanup job failed: %v", err)
	}
}
