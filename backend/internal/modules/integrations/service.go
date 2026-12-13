package integrations

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"strings"

	"github.com/google/uuid"

	"github.com/pcxx/ops-platform/internal/apperr"
	"github.com/pcxx/ops-platform/internal/cryptox"
	"github.com/pcxx/ops-platform/internal/identity"
	"github.com/pcxx/ops-platform/internal/modules/audit"
	"github.com/pcxx/ops-platform/internal/ports"
)

// View 是集成的对外表示。Secret 永不回传，只告知「有没有配」。
type View struct {
	ID            string  `json:"id"`
	Kind          string  `json:"kind"`
	Name          string  `json:"name"`
	BaseURL       string  `json:"baseUrl"`
	Username      string  `json:"username"`
	HasSecret     bool    `json:"hasSecret"`
	VerifySSL     bool    `json:"verifySsl"`
	Enabled       bool    `json:"enabled"`
	LastStatus    string  `json:"lastStatus"`
	LastCheckedAt *string `json:"lastCheckedAt"`
	LastError     string  `json:"lastError"`
	CreatedAt     string  `json:"createdAt"`
}

// TestResult 是连通性测试结果，成功时带上游返回的身份信息。
type TestResult struct {
	OK        bool   `json:"ok"`
	Message   string `json:"message"`
	Identity  string `json:"identity"`
	Version   string `json:"version"`
	LatencyMS int64  `json:"latencyMs"`
	CheckedAt string `json:"checkedAt"`
}

type CreateInput struct {
	Kind      string
	Name      string
	BaseURL   string
	Username  string
	Secret    string
	VerifySSL bool
	Enabled   bool
}

// UpdateInput 用指针表达「这次改哪些字段」。
// Secret 留空表示「不修改」，这是最容易出错的地方：不能用空串覆盖已有 token。
type UpdateInput struct {
	Name      *string
	BaseURL   *string
	Username  *string
	Secret    *string
	VerifySSL *bool
	Enabled   *bool
}

type Service struct {
	repo   *Repository
	audit  *audit.Repository
	cipher *cryptox.Cipher
	log    *slog.Logger
}

func NewService(repo *Repository, cipher *cryptox.Cipher, auditRepo *audit.Repository, log *slog.Logger) *Service {
	return &Service{repo: repo, audit: auditRepo, cipher: cipher, log: log}
}

func (s *Service) List(ctx context.Context, kind string) ([]View, error) {
	if kind != "" && kind != KindJenkins && kind != KindGitLab && kind != KindGitee {
		return nil, apperr.Validation("kind 只能是 jenkins、gitlab 或 gitee", nil)
	}
	rows, err := s.repo.List(ctx, kind)
	if err != nil {
		return nil, err
	}
	out := make([]View, 0, len(rows))
	for _, row := range rows {
		out = append(out, toView(row))
	}
	return out, nil
}

func (s *Service) Detail(ctx context.Context, id string) (View, error) {
	row, err := s.repo.FindByID(ctx, id)
	if err != nil {
		return View{}, err
	}
	if row == nil {
		return View{}, apperr.NotFound("集成")
	}
	return toView(*row), nil
}

// RevealSecret 返回凭据明文，仅用于「编辑集成」时核对当前配置。
// 只有管理员能调用，且每次查看都落审计：能看明文这件事必须留痕。
func (s *Service) RevealSecret(ctx context.Context, id string, actor identity.User) (string, error) {
	row, err := s.repo.FindByID(ctx, id)
	if err != nil {
		return "", err
	}
	if row == nil {
		return "", apperr.NotFound("集成")
	}
	secret, err := s.cipher.Decrypt(row.Secret)
	if err != nil {
		return "", apperr.Internal("解密凭据失败，请重新录入该凭据", err)
	}
	s.record(ctx, actor, "integration.reveal_secret", row.ID, row.Kind+"/"+row.Name)
	return secret, nil
}

// validateBaseURL 拦住「看着像地址但永远连不上」的输入。
// 典型是编辑时把 // 丢了（http:127.0.0.1:18080）：不校验也能入库，
// 只有点「测试连接」时才在 upstream 报一个看不懂的错误。
func validateBaseURL(raw string) error {
	value := strings.TrimSpace(raw)
	parsed, err := url.Parse(value)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return apperr.Validation(fmt.Sprintf("集成地址不合法：%s（应形如 http://host:port）", value), nil)
	}
	return nil
}

func (s *Service) Create(ctx context.Context, in CreateInput, actor identity.User) (View, error) {
	if in.Kind != KindJenkins && in.Kind != KindGitLab && in.Kind != KindGitee {
		return View{}, apperr.Validation("集成类型只能是 jenkins、gitlab 或 gitee", nil)
	}
	if strings.TrimSpace(in.Name) == "" {
		return View{}, apperr.Validation("集成名称不能为空", nil)
	}
	if strings.TrimSpace(in.BaseURL) == "" {
		return View{}, apperr.Validation("地址不能为空", nil)
	}
	if err := validateBaseURL(in.BaseURL); err != nil {
		return View{}, err
	}
	if strings.TrimSpace(in.Secret) == "" {
		field := "API Token"
		switch in.Kind {
		case KindGitLab:
			field = "Personal Access Token"
		case KindGitee:
			field = "Gitee Access Token"
		}
		return View{}, apperr.Validation(field+" 不能为空", nil)
	}

	// 同名同类型直接拒绝，避免界面上出现两个「prod-jenkins」分不清。
	if existing, err := s.repo.FindByName(ctx, in.Kind, strings.TrimSpace(in.Name)); err != nil {
		return View{}, err
	} else if existing != nil {
		return View{}, apperr.Conflict("同类型下已存在同名集成：" + in.Name)
	}

	secret, err := s.cipher.Encrypt(in.Secret)
	if err != nil {
		return View{}, apperr.Internal("加密凭据失败", err)
	}

	row := Row{
		ID:        uuid.NewString(),
		Kind:      in.Kind,
		Name:      strings.TrimSpace(in.Name),
		BaseURL:   strings.TrimRight(strings.TrimSpace(in.BaseURL), "/"),
		Username:  strings.TrimSpace(in.Username),
		Secret:    secret,
		VerifySSL: in.VerifySSL,
		Enabled:   in.Enabled,
	}
	if err := s.repo.Insert(ctx, row); err != nil {
		return View{}, err
	}
	s.record(ctx, actor, "integration.create", row.ID, fmt.Sprintf("%s/%s", row.Kind, row.Name))

	created, err := s.repo.FindByID(ctx, row.ID)
	if err != nil || created == nil {
		return View{}, apperr.Internal("读取新建集成失败", err)
	}
	return toView(*created), nil
}

func (s *Service) Update(ctx context.Context, id string, in UpdateInput, actor identity.User) (View, error) {
	row, err := s.repo.FindByID(ctx, id)
	if err != nil {
		return View{}, err
	}
	if row == nil {
		return View{}, apperr.NotFound("集成")
	}

	if in.Name != nil {
		name := strings.TrimSpace(*in.Name)
		if name == "" {
			return View{}, apperr.Validation("集成名称不能为空", nil)
		}
		if name != row.Name {
			if existing, err := s.repo.FindByName(ctx, row.Kind, name); err != nil {
				return View{}, err
			} else if existing != nil && existing.ID != id {
				return View{}, apperr.Conflict("同类型下已存在同名集成：" + name)
			}
		}
		row.Name = name
	}
	if in.BaseURL != nil {
		if err := validateBaseURL(*in.BaseURL); err != nil {
			return View{}, err
		}
		row.BaseURL = strings.TrimRight(strings.TrimSpace(*in.BaseURL), "/")
	}
	if in.Username != nil {
		row.Username = strings.TrimSpace(*in.Username)
	}
	// 关键：空字符串表示「不修改」，不是「清空 token」。
	// 否则用户在编辑页只改个名字，token 就被清掉了。
	if in.Secret != nil && strings.TrimSpace(*in.Secret) != "" {
		secret, err := s.cipher.Encrypt(*in.Secret)
		if err != nil {
			return View{}, apperr.Internal("加密凭据失败", err)
		}
		row.Secret = secret
	}
	if in.VerifySSL != nil {
		row.VerifySSL = *in.VerifySSL
	}
	if in.Enabled != nil {
		row.Enabled = *in.Enabled
	}

	if err := s.repo.Update(ctx, *row); err != nil {
		return View{}, err
	}
	s.record(ctx, actor, "integration.update", row.ID, row.Kind+"/"+row.Name)

	updated, err := s.repo.FindByID(ctx, id)
	if err != nil || updated == nil {
		return View{}, apperr.Internal("读取更新后的集成失败", err)
	}
	return toView(*updated), nil
}

func (s *Service) Remove(ctx context.Context, id string, actor identity.User) error {
	row, err := s.repo.FindByID(ctx, id)
	if err != nil {
		return err
	}
	if row == nil {
		return apperr.NotFound("集成")
	}
	if err := s.repo.Delete(ctx, id); err != nil {
		return err
	}
	s.record(ctx, actor, "integration.delete", id, row.Kind+"/"+row.Name)
	return nil
}

// Test 做一次真实连通性探测，并把结果写回表里，界面上可显示「上次检测」。
func (s *Service) Test(ctx context.Context, id string) (TestResult, error) {
	row, err := s.repo.FindByID(ctx, id)
	if err != nil {
		return TestResult{}, err
	}
	if row == nil {
		return TestResult{}, apperr.NotFound("集成")
	}

	start := nowMS()
	result, probeErr := s.probe(ctx, *row)
	result.LatencyMS = nowMS() - start
	result.CheckedAt = nowString()

	if probeErr != nil {
		// 失败不算服务端错误：这是「配置不对」而不是「平台坏了」，
		// 返回 200 + ok=false，前端直接展示原因，用户改完再测。
		_ = s.repo.MarkProbe(ctx, id, "failed", probeErr.Error())
		return TestResult{OK: false, Message: probeErr.Error(), LatencyMS: result.LatencyMS, CheckedAt: result.CheckedAt}, nil
	}

	_ = s.repo.MarkProbe(ctx, id, "ok", "")
	// 把 token 对应的账号名回填到列表，运维不用再猜「这个 token 是谁的」。
	_ = s.repo.SetUsernameIfEmpty(ctx, id, result.Identity)
	result.OK = true
	return result, nil
}

func (s *Service) probe(ctx context.Context, row Row) (TestResult, error) {
	switch row.Kind {
	case KindJenkins:
		client, err := s.jenkinsClient(row)
		if err != nil {
			return TestResult{}, err
		}
		info, err := client.Ping(ctx)
		if err != nil {
			return TestResult{}, err
		}
		return TestResult{
			Message:  fmt.Sprintf("Jenkins %s 连接正常", info.Version),
			Identity: row.Username,
			Version:  info.Version,
		}, nil
	case KindGitLab, KindGitee:
		client, err := s.repoClient(row)
		if err != nil {
			return TestResult{}, err
		}
		user, err := client.Ping(ctx)
		if err != nil {
			return TestResult{}, err
		}
		label := "GitLab"
		if row.Kind == KindGitee {
			label = "Gitee"
		}
		return TestResult{
			Message:  fmt.Sprintf("%s 连接正常，当前账号 %s（%s）", label, user.Username, user.Name),
			Identity: user.Username,
		}, nil
	}
	return TestResult{}, fmt.Errorf("不支持的集成类型 %q", row.Kind)
}

// JenkinsJobs 供前端「选择任务」下拉使用。
func (s *Service) JenkinsJobs(ctx context.Context, id string) ([]JenkinsJob, error) {
	row, err := s.requireKind(ctx, id, KindJenkins)
	if err != nil {
		return nil, err
	}
	client, err := s.jenkinsClient(*row)
	if err != nil {
		return nil, err
	}
	jobs, err := client.Jobs(ctx)
	if err != nil {
		return nil, apperr.Upstream("读取 Jenkins 任务列表失败", err)
	}
	return jobs, nil
}

func (s *Service) GitLabProjects(ctx context.Context, id, search string) ([]GitLabProject, error) {
	row, err := s.requireRepo(ctx, id)
	if err != nil {
		return nil, err
	}
	client, err := s.repoClient(*row)
	if err != nil {
		return nil, err
	}
	projects, err := client.Projects(ctx, search, 50)
	if err != nil {
		return nil, apperr.Upstream("读取 GitLab 项目列表失败", err)
	}
	return projects, nil
}

func (s *Service) GitLabBranches(ctx context.Context, id, project string) ([]GitLabBranch, error) {
	row, err := s.requireRepo(ctx, id)
	if err != nil {
		return nil, err
	}
	client, err := s.repoClient(*row)
	if err != nil {
		return nil, err
	}
	branches, err := client.Branches(ctx, project, 100)
	if err != nil {
		return nil, apperr.Upstream("读取分支列表失败", err)
	}
	return branches, nil
}

func (s *Service) GitLabCommits(ctx context.Context, id, project, branch string) ([]GitLabCommit, error) {
	row, err := s.requireRepo(ctx, id)
	if err != nil {
		return nil, err
	}
	client, err := s.repoClient(*row)
	if err != nil {
		return nil, err
	}
	commits, err := client.Commits(ctx, project, branch, 30)
	if err != nil {
		return nil, apperr.Upstream("读取提交记录失败", err)
	}
	return commits, nil
}

// ── 供发布模块使用 ──────────────────────────────────────────

// JenkinsFor 按集成 ID 返回可直接用于流水线的 CI 客户端。
//
// 返回 error 而不是静默回落：服务显式绑定了某个 Jenkins，
// 结果悄悄用了另一套，是运维平台里最危险的行为。
func (s *Service) JenkinsFor(ctx context.Context, integrationID string) (ports.Jenkins, error) {
	if strings.TrimSpace(integrationID) == "" {
		return nil, fmt.Errorf("服务未绑定 Jenkins 集成")
	}
	row, err := s.repo.FindByID(ctx, integrationID)
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, fmt.Errorf("服务绑定的 Jenkins 集成不存在（可能已被删除），请到「集成管理」重新绑定")
	}
	if row.Kind != KindJenkins {
		return nil, fmt.Errorf("集成 %q 不是 Jenkins 类型", row.Name)
	}
	if !row.Enabled {
		return nil, fmt.Errorf("Jenkins 集成 %q 已被停用", row.Name)
	}
	client, err := s.jenkinsClient(*row)
	if err != nil {
		return nil, err
	}
	return NewJenkinsAdapter(client), nil
}

// LatestCommit 返回分支最新提交，用于创建发布单时记录真实的 commit sha。
func (s *Service) LatestCommit(ctx context.Context, integrationID, project, branch string) (string, string, error) {
	if strings.TrimSpace(integrationID) == "" || strings.TrimSpace(project) == "" {
		return "", "", fmt.Errorf("服务未绑定 GitLab 项目")
	}
	row, err := s.repo.FindByID(ctx, integrationID)
	if err != nil {
		return "", "", err
	}
	if row == nil {
		return "", "", fmt.Errorf("服务绑定的 GitLab 集成不存在")
	}
	client, err := s.gitlabClient(*row)
	if err != nil {
		return "", "", err
	}
	commits, err := client.Commits(ctx, project, branch, 1)
	if err != nil {
		return "", "", err
	}
	if len(commits) == 0 {
		return "", "", fmt.Errorf("分支 %s 没有任何提交", branch)
	}
	return commits[0].ID, commits[0].Title, nil
}

// ── 内部 ────────────────────────────────────────────────────

func (s *Service) requireKind(ctx context.Context, id, kind string) (*Row, error) {
	row, err := s.repo.FindByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, apperr.NotFound("集成")
	}
	if row.Kind != kind {
		return nil, apperr.Validation(fmt.Sprintf("集成 %q 不是 %s 类型", row.Name, kind), nil)
	}
	if !row.Enabled {
		return nil, apperr.StateInvalid(fmt.Sprintf("集成 %q 已停用", row.Name))
	}
	return row, nil
}

func (s *Service) jenkinsClient(row Row) (*Jenkins, error) {
	token, err := s.cipher.Decrypt(row.Secret)
	if err != nil {
		return nil, apperr.Internal("解密 Jenkins Token 失败，请重新录入", err)
	}
	client, err := NewJenkins(row.BaseURL, row.Username, token, row.VerifySSL)
	if err != nil {
		return nil, apperr.Validation("Jenkins 地址不合法: "+err.Error(), nil)
	}
	return client, nil
}

// repoHost 是 GitLab / Gitee 的共同能力，发布模块只依赖这组只读查询。
type repoHost interface {
	Ping(ctx context.Context) (GitLabUser, error)
	Projects(ctx context.Context, search string, limit int) ([]GitLabProject, error)
	Branches(ctx context.Context, project string, limit int) ([]GitLabBranch, error)
	Commits(ctx context.Context, project, branch string, limit int) ([]GitLabCommit, error)
}

// requireRepo 取出「代码仓库类」集成（GitLab 或 Gitee）并检查启用状态。
func (s *Service) requireRepo(ctx context.Context, id string) (*Row, error) {
	row, err := s.repo.FindByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, apperr.NotFound("集成")
	}
	if row.Kind != KindGitLab && row.Kind != KindGitee {
		return nil, apperr.Validation(fmt.Sprintf("集成 %q 不是代码仓库类型", row.Name), nil)
	}
	if !row.Enabled {
		return nil, apperr.StateInvalid(fmt.Sprintf("集成 %q 已停用", row.Name))
	}
	return row, nil
}

func (s *Service) repoClient(row Row) (repoHost, error) {
	switch row.Kind {
	case KindGitLab:
		return s.gitlabClient(row)
	case KindGitee:
		return s.giteeClient(row)
	}
	return nil, apperr.Validation("不支持的代码仓库类型："+row.Kind, nil)
}

func (s *Service) giteeClient(row Row) (*Gitee, error) {
	token, err := s.cipher.Decrypt(row.Secret)
	if err != nil {
		return nil, apperr.Internal("解密 Gitee Token 失败，请重新录入", err)
	}
	client, err := NewGitee(row.BaseURL, token, row.VerifySSL)
	if err != nil {
		return nil, apperr.Validation("Gitee 地址不合法: "+err.Error(), nil)
	}
	return client, nil
}

func (s *Service) gitlabClient(row Row) (*GitLab, error) {
	token, err := s.cipher.Decrypt(row.Secret)
	if err != nil {
		return nil, apperr.Internal("解密 GitLab Token 失败，请重新录入", err)
	}
	client, err := NewGitLab(row.BaseURL, token, row.VerifySSL)
	if err != nil {
		return nil, apperr.Validation("GitLab 地址不合法: "+err.Error(), nil)
	}
	return client, nil
}

func (s *Service) record(ctx context.Context, actor identity.User, action, targetID, detail string) {
	if s.audit == nil {
		return
	}
	_ = s.audit.Record(ctx, audit.Entry{
		ActorID: actor.ID, ActorName: actor.Name,
		Action: action, TargetType: "integration", TargetID: targetID, Detail: detail,
	})
}

func toView(row Row) View {
	return View{
		ID:            row.ID,
		Kind:          row.Kind,
		Name:          row.Name,
		BaseURL:       row.BaseURL,
		Username:      row.Username,
		HasSecret:     row.Secret != "",
		VerifySSL:     row.VerifySSL,
		Enabled:       row.Enabled,
		LastStatus:    row.LastStatus,
		LastCheckedAt: row.LastCheckedAt,
		LastError:     row.LastError,
		CreatedAt:     row.CreatedAt,
	}
}
