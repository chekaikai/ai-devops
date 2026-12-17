package service

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	pathpkg "path"
	"strings"

	"github.com/go-sql-driver/mysql"

	"github.com/pcxx/ops-platform/internal/apperr"
	"github.com/pcxx/ops-platform/internal/identity"
	"github.com/pcxx/ops-platform/internal/pipeline/dsl"
	"github.com/pcxx/ops-platform/internal/pipeline/model"
)

// gitDelivery 是一次 Git 推送触发对应的投递记录：
// 以 (pipeline_id, commit_sha) 唯一，保证仓库重复投递同一个 commit 时只跑一次。
type gitDelivery struct {
	commit string
	branch string
}

// PushOutcome 是一次 Git 推送触发的结果。
// Ignored 表示推送分支与绑定分支不一致（或为删除分支），平台按幂等语义返回成功但不执行。
type PushOutcome struct {
	Ignored     bool
	Duplicate   bool
	Synced      bool
	Version     int
	ExecutionID string
	Execution   *model.Execution
}

// ParseYAML 解析并校验一份流水线 YAML（不落库），供编辑器实时校验与导入/同步复用。
func (s *Service) ParseYAML(raw string) (*dsl.Result, error) {
	result, err := dsl.Parse([]byte(raw))
	if err != nil {
		var parseErr *dsl.ParseError
		if errors.As(err, &parseErr) {
			return nil, apperr.Validation("流水线 YAML 不合法", parseErr.Problems)
		}
		return nil, apperr.Validation(err.Error(), nil)
	}
	def, err := s.checkDefinition(result.Definition)
	if err != nil {
		return nil, err
	}
	result.Definition = def
	return result, nil
}

// RenderYAML 把可视化编辑的定义转成 YAML 文本。
func (s *Service) RenderYAML(def model.Definition) (string, error) {
	text, err := dsl.Render(def)
	if err != nil {
		return "", apperr.Validation("生成 YAML 失败："+err.Error(), nil)
	}
	return text, nil
}

// ImportFromGit 读取服务仓库里的 YAML 并创建一条绑定该仓库的流水线。
func (s *Service) ImportFromGit(ctx context.Context, in ImportInput, actor identity.User) (*Detail, error) {
	if s.source == nil {
		return nil, apperr.StateInvalid("平台未配置代码仓库读取能力，无法从仓库导入")
	}
	serviceID := strings.TrimSpace(in.ServiceID)
	if serviceID == "" {
		return nil, apperr.Validation("请选择要导入的服务", nil)
	}
	branch, err := s.resolveBranch(ctx, serviceID, in.Branch)
	if err != nil {
		return nil, err
	}
	filePath, err := validateSourcePath(in.Path)
	if err != nil {
		return nil, err
	}
	content, commit, err := s.source.ReadFile(ctx, serviceID, branch, filePath)
	if err != nil {
		return nil, err
	}
	result, err := s.ParseYAML(string(content))
	if err != nil {
		return nil, withRepoFileContext(err, branch, filePath, commit)
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		name = strings.TrimSpace(result.Name)
	}
	if name == "" {
		return nil, apperr.Validation("流水线 YAML 缺少 name，请在导入时填写流水线名称", nil)
	}
	description := strings.TrimSpace(in.Description)
	if description == "" {
		description = result.Description
	}
	note := strings.TrimSpace(in.Note)
	if note == "" {
		note = fmt.Sprintf("导入自仓库 %s:%s @%s", branch, filePath, shortSHA(commit))
	}
	// 通过 Create 走同一套校验与事务：绑定字段、原始 YAML、v1 快照一次写入。
	detail, err := s.Create(ctx, PipelineInput{
		Name:        name,
		Description: description,
		Enabled:     in.Enabled,
		YAML:        string(content),
		Source:      &SourceInput{ServiceID: serviceID, Branch: branch, Path: filePath, Commit: commit},
		Note:        truncate(note, 512),
	}, actor)
	if err != nil {
		return nil, err
	}
	s.record(ctx, actor, "pipeline.import", detail.ID, fmt.Sprintf("从仓库 %s:%s @%s 导入", branch, filePath, shortSHA(commit)))
	return detail, nil
}

// SyncFromGit 重新读取绑定分支上的 YAML：内容有变化就追加新版本，没变化只更新同步提交。
func (s *Service) SyncFromGit(ctx context.Context, id string, actor identity.User) (*Detail, error) {
	p, err := s.repo.GetPipeline(ctx, id)
	if err != nil {
		return nil, err
	}
	if p.SourceType != model.SourceGit || p.SourceServiceID == "" {
		return nil, apperr.StateInvalid("该流水线未绑定代码仓库")
	}
	if s.source == nil {
		return nil, apperr.StateInvalid("平台未配置代码仓库读取能力，无法同步")
	}
	branch, err := s.resolveBranch(ctx, p.SourceServiceID, p.SourceBranch)
	if err != nil {
		return nil, err
	}
	filePath, err := validateSourcePath(p.SourcePath)
	if err != nil {
		return nil, err
	}
	content, commit, err := s.source.ReadFile(ctx, p.SourceServiceID, branch, filePath)
	if err != nil {
		return nil, err
	}
	version, changed, err := s.applyRepoContent(ctx, p, content, branch, filePath, commit, actorName(actor))
	if err != nil {
		return nil, withRepoFileContext(err, branch, filePath, commit)
	}
	if changed {
		s.record(ctx, actor, "pipeline.sync", id, fmt.Sprintf("从仓库 %s:%s @%s 同步到 v%d", branch, filePath, shortSHA(commit), version))
	} else {
		s.record(ctx, actor, "pipeline.sync", id, fmt.Sprintf("仓库 %s:%s 无变更（@%s）", branch, filePath, shortSHA(commit)))
	}
	return s.Get(ctx, id)
}

// GitWebhookAuth 封装一次 Git Push Webhook 的鉴权凭据：
// 支持共享密钥头（X-Webhook-Token / X-Gitlab-Token / X-Gitee-Token）
// 或 GitHub 风格的 HMAC-SHA256 签名（X-Hub-Signature-256: sha256=<hex>）。
type GitWebhookAuth struct {
	Token           string
	HubSignature256 string
	RawBody         []byte
}

// HandleGitPush 处理代码仓库的推送事件：校验共享密钥 → 同步 YAML → 触发一次执行。
//
// 幂等性由 pipeline_git_deliveries 的 (pipeline_id, commit_sha) 主键保证：
// 同一个 commit 重复投递只会产生一次执行，即使并发投递也只会有一条插入成功。
func (s *Service) HandleGitPush(ctx context.Context, pipelineID, token, branch, commit string) (*PushOutcome, error) {
	return s.HandleGitPushAuth(ctx, pipelineID, GitWebhookAuth{Token: token}, branch, commit)
}

// HandleGitPushAuth 支持共享密钥或 HMAC-SHA256 签名的推送事件处理入口。
func (s *Service) HandleGitPushAuth(ctx context.Context, pipelineID string, auth GitWebhookAuth, branch, commit string) (*PushOutcome, error) {
	p, err := s.repo.GetPipeline(ctx, pipelineID)
	if err != nil {
		return nil, err
	}
	if !verifyGitWebhookAuth(p.WebhookToken, auth) {
		return nil, apperr.Unauthorized("Git Webhook 鉴权失败")
	}
	if p.SourceType != model.SourceGit || p.SourceServiceID == "" {
		return nil, apperr.StateInvalid("该流水线未绑定代码仓库，不能通过推送触发")
	}
	branch = strings.TrimSpace(branch)
	commit = strings.TrimSpace(commit)
	if commit == "" || strings.Trim(commit, "0") == "" {
		// 删除分支等没有提交的推送，不触发执行。
		return &PushOutcome{Ignored: true}, nil
	}
	if branch == "" {
		branch = p.SourceBranch
	}
	if branch == "" || (p.SourceBranch != "" && branch != p.SourceBranch) {
		return &PushOutcome{Ignored: true}, nil
	}
	if existing, lookupErr := s.repo.GitDeliveryExecution(ctx, pipelineID, commit); lookupErr == nil {
		return &PushOutcome{Duplicate: true, ExecutionID: existing}, nil
	} else if !errors.Is(lookupErr, sql.ErrNoRows) {
		return nil, lookupErr
	}
	if s.source == nil {
		return nil, apperr.StateInvalid("平台未配置代码仓库读取能力，无法同步流水线定义")
	}
	filePath, err := validateSourcePath(p.SourcePath)
	if err != nil {
		return nil, err
	}
	content, sha, err := s.source.ReadFile(ctx, p.SourceServiceID, branch, filePath)
	if err != nil {
		return nil, err
	}
	version, synced, err := s.applyRepoContent(ctx, p, content, branch, filePath, sha, "Git")
	if err != nil {
		return nil, withRepoFileContext(err, branch, filePath, sha)
	}
	gitActor := identity.User{Name: "Git"}
	if synced {
		s.record(ctx, gitActor, "pipeline.sync", pipelineID, fmt.Sprintf("推送 %s@%s 触发同步到 v%d", branch, shortSHA(sha), version))
	}
	ex, err := s.Run(ctx, pipelineID, RunInput{
		Trigger: "webhook",
		Variables: map[string]string{
			"GIT_BRANCH":      branch,
			"GIT_COMMIT":      sha,
			"GIT_PUSH_COMMIT": commit,
		},
		gitDelivery: &gitDelivery{commit: commit, branch: branch},
	}, gitActor)
	if err != nil {
		var duplicate *mysql.MySQLError
		if errors.As(err, &duplicate) && duplicate.Number == 1062 {
			if id, lookupErr := s.repo.GitDeliveryExecution(ctx, pipelineID, commit); lookupErr == nil {
				return &PushOutcome{Duplicate: true, ExecutionID: id}, nil
			}
		}
		return nil, err
	}
	return &PushOutcome{ExecutionID: ex.ID, Execution: ex, Version: version, Synced: synced}, nil
}

// ── 内部辅助 ─────────────────────────────────────────────────

// applyRepoContent 把仓库里读到的 YAML 落到流水线：
// 与最新版本一致时不产生新版本（避免每次推送都刷版本号），有变化才追加版本。
func (s *Service) applyRepoContent(ctx context.Context, p *model.Pipeline, content []byte, branch, filePath, commit, actor string) (int, bool, error) {
	result, err := s.ParseYAML(string(content))
	if err != nil {
		return 0, false, err
	}
	latest, _, err := s.repo.VersionDefinition(ctx, p.ID, p.LatestVersion)
	if err != nil {
		return 0, false, err
	}
	version := p.LatestVersion
	changed := !definitionEquals(*latest, result.Definition)
	if changed {
		note := fmt.Sprintf("从仓库 %s:%s @%s 同步", branch, filePath, shortSHA(commit))
		next, _, err := s.repo.AddVersion(ctx, p.ID, result.Definition, truncate(note, 512), actor, p.Name, p.Description, nil, string(content))
		if err != nil {
			return 0, false, err
		}
		version = next
	}
	updated := *p
	updated.SourceBranch = branch
	updated.SourcePath = filePath
	updated.SourceCommit = commit
	if err := s.repo.UpdateSource(ctx, p.ID, &updated); err != nil {
		return 0, false, err
	}
	return version, changed, nil
}

func (s *Service) resolveBranch(ctx context.Context, serviceID, branch string) (string, error) {
	branch = strings.TrimSpace(branch)
	if branch != "" {
		if err := validateBranch(branch); err != nil {
			return "", err
		}
		return branch, nil
	}
	if s.source == nil {
		return "", apperr.Validation("请填写分支", nil)
	}
	def, err := s.source.DefaultBranch(ctx, serviceID)
	if err != nil {
		return "", err
	}
	def = strings.TrimSpace(def)
	if def == "" {
		def = "master"
	}
	if err := validateBranch(def); err != nil {
		return "", err
	}
	return def, nil
}

func validateBranch(branch string) error {
	if len(branch) > 191 {
		return apperr.Validation("分支名不能超过 191 个字符", nil)
	}
	if strings.HasPrefix(branch, "-") || strings.ContainsAny(branch, " \t\r\n") {
		return apperr.Validation("分支名不合法", nil)
	}
	return nil
}

func validateSourcePath(raw string) (string, error) {
	value := strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/"))
	if value == "" {
		return dsl.DefaultPath, nil
	}
	if strings.HasPrefix(value, "/") {
		return "", apperr.Validation("流水线文件路径必须是仓库内的相对路径", nil)
	}
	cleaned := pathpkg.Clean(strings.TrimPrefix(value, "./"))
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", apperr.Validation("流水线文件路径不能越出仓库目录", nil)
	}
	if len(cleaned) > 255 {
		return "", apperr.Validation("流水线文件路径不能超过 255 个字符", nil)
	}
	return cleaned, nil
}

// applySource 校验仓库绑定并写入 Pipeline 的 source_* 字段。
// Webhook 密钥只在首次绑定或缺失时生成，更新绑定不会改变已有密钥（避免已配置的 Webhook 失效）。
func applySource(p *model.Pipeline, src *SourceInput) error {
	serviceID := strings.TrimSpace(src.ServiceID)
	if serviceID == "" {
		return apperr.Validation("绑定代码仓库时必须选择服务", nil)
	}
	if len(serviceID) > 64 {
		return apperr.Validation("服务 ID 不合法", nil)
	}
	branch := strings.TrimSpace(src.Branch)
	if branch != "" {
		if err := validateBranch(branch); err != nil {
			return err
		}
	}
	filePath, err := validateSourcePath(src.Path)
	if err != nil {
		return err
	}
	if len(strings.TrimSpace(src.Commit)) > 64 {
		return apperr.Validation("提交 SHA 不合法", nil)
	}
	p.SourceType = model.SourceGit
	p.SourceServiceID = serviceID
	p.SourceBranch = branch
	p.SourcePath = filePath
	p.SourceCommit = strings.TrimSpace(src.Commit)
	if p.WebhookToken == "" {
		token, err := newWebhookToken()
		if err != nil {
			return apperr.Internal("生成 Webhook 密钥失败", err)
		}
		p.WebhookToken = token
	}
	return nil
}

func newWebhookToken() (string, error) {
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

func tokenMatches(expected, supplied string) bool {
	if expected == "" || supplied == "" {
		return false
	}
	e := sha256.Sum256([]byte(expected))
	s := sha256.Sum256([]byte(supplied))
	return subtle.ConstantTimeCompare(e[:], s[:]) == 1
}

// signature256Matches 校验 GitHub 风格的 X-Hub-Signature-256 头（格式 sha256=<64 hex>）。
func signature256Matches(secret string, body []byte, header string) bool {
	if secret == "" || len(body) == 0 {
		return false
	}
	hexSig, ok := strings.CutPrefix(strings.TrimSpace(header), "sha256=")
	if !ok || hexSig == "" {
		return false
	}
	supplied, err := hex.DecodeString(hexSig)
	if err != nil || len(supplied) != sha256.Size {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	return hmac.Equal(mac.Sum(nil), supplied)
}

func verifyGitWebhookAuth(secret string, auth GitWebhookAuth) bool {
	if tokenMatches(secret, auth.Token) {
		return true
	}
	return signature256Matches(secret, auth.RawBody, auth.HubSignature256)
}

// definitionEquals 比较两份定义是否语义一致（忽略版本号）：
// JSON 序列化对结构体字段与 map key 都是确定性的，可以直接比较字节。
func definitionEquals(a, b model.Definition) bool {
	a.Version, b.Version = 0, 0
	ra, errA := json.Marshal(a)
	rb, errB := json.Marshal(b)
	return errA == nil && errB == nil && bytes.Equal(ra, rb)
}

func shortSHA(sha string) string {
	sha = strings.TrimSpace(sha)
	if len(sha) > 8 {
		return sha[:8]
	}
	return sha
}

// withRepoFileContext 给仓库文件相关的校验错误补上来源信息，方便用户定位是哪次提交的问题。
func withRepoFileContext(err error, branch, filePath, commit string) error {
	var appErr *apperr.Error
	if !errors.As(err, &appErr) {
		return err
	}
	prefix := fmt.Sprintf("仓库 %s:%s @%s：", branch, filePath, shortSHA(commit))
	clone := *appErr
	clone.Message = prefix + appErr.Message
	return &clone
}
