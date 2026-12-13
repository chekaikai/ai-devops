package assistant

// 发布类变更的两阶段确认。
//
// 模型只负责「生成提案」：说明要做什么、参数是什么；真正下发必须由用户在对话里
// 点「确认执行」，前端再带着一次性令牌调用 POST /api/assistant/actions。
// 这样自然语言永远不会直接触发生产变更，同时把「谁发起的、改了什么」留在审计里。
//
// 提案存在进程内存里：10 分钟过期、一次性、绑定发起人。不落库是为了避免为了
// 一个短生命周期凭证新增表；重启后旧提案自然失效，用户可以重新发起。

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/pcxx/ops-platform/internal/apperr"
	"github.com/pcxx/ops-platform/internal/httpapi"
	"github.com/pcxx/ops-platform/internal/identity"
	"github.com/pcxx/ops-platform/internal/modules/audit"
	"github.com/pcxx/ops-platform/internal/modules/catalog"
	"github.com/pcxx/ops-platform/internal/modules/releases"
	"github.com/pcxx/ops-platform/internal/modules/settings"
)

// 提案类型。
const (
	ActionRelease      = "release"
	ActionQuickRelease = "quick_release"
	ActionRollback     = "rollback"
	ActionCancel       = "cancel"
	ActionRetry        = "retry"

	proposalTTL = 10 * time.Minute
)

// ActionProposal 是前端渲染的确认卡片（不含任何可直接调用的后端句柄）。
type ActionProposal struct {
	Token     string `json:"token"`
	Type      string `json:"type"`
	Title     string `json:"title"`
	Service   string `json:"service,omitempty"`
	Env       string `json:"env,omitempty"`
	Version   string `json:"version,omitempty"`
	ReleaseID string `json:"releaseId,omitempty"`
	// Note 是执行前必须让用户看到的额外说明（例如「回滚会立即下发」）。
	Note      string `json:"note,omitempty"`
	ExpiresAt string `json:"expiresAt"`
}

// ActionResult 是确认执行后的结果。
type ActionResult struct {
	Type        string `json:"type"`
	ReleaseID   string `json:"releaseId"`
	ServiceName string `json:"serviceName"`
	Env         string `json:"env"`
	Version     string `json:"version"`
	Status      string `json:"status"`
	Message     string `json:"message"`
}

// proposal 是提案的服务端记录，前端拿到的 Token 只是它的随机键。
type proposal struct {
	Type      string
	ActorID   string
	ServiceID string
	Env       string
	Version   string
	Branch    string
	ReleaseID string
	ExpiresAt time.Time
}

// ── 提案存储 ────────────────────────────────────────────────

func (s *Service) putProposal(rec proposal) (string, time.Time, error) {
	buf := make([]byte, 18)
	if _, err := rand.Read(buf); err != nil {
		return "", time.Time{}, apperr.Internal("生成确认令牌失败", err)
	}
	token := base64.RawURLEncoding.EncodeToString(buf)

	now := time.Now()
	rec.ExpiresAt = now.Add(proposalTTL)

	s.actionsMu.Lock()
	defer s.actionsMu.Unlock()
	// 顺手清理过期提案：数量很少，遍历成本可以忽略。
	for key, item := range s.actions {
		if now.After(item.ExpiresAt) {
			delete(s.actions, key)
		}
	}
	s.actions[token] = rec
	return token, rec.ExpiresAt, nil
}

// takeProposal 取出并删除提案：一次性凭证，取出后不可再用。
func (s *Service) takeProposal(token, actorID string) (proposal, error) {
	key := strings.TrimSpace(token)
	if key == "" {
		return proposal{}, apperr.Validation("缺少确认令牌", nil)
	}

	s.actionsMu.Lock()
	defer s.actionsMu.Unlock()
	rec, ok := s.actions[key]
	if !ok {
		return proposal{}, apperr.Conflict("提案不存在或已执行过，请重新发起")
	}
	delete(s.actions, key)
	if time.Now().After(rec.ExpiresAt) {
		return proposal{}, apperr.Conflict("提案已过期，请重新发起")
	}
	if rec.ActorID != actorID {
		return proposal{}, apperr.Forbidden("提案只能由发起人本人确认执行")
	}
	return rec, nil
}

// ── 权限与开关 ──────────────────────────────────────────────

// writeEnabled 读取「允许助手发起变更」开关，默认关闭。
func (s *Service) writeEnabled(ctx context.Context) bool {
	if s.settings == nil {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(s.settings.Value(ctx, settings.KeyAssistantWriteEnabled)), "true")
}

// requireWriter 是写工具与执行接口的共同闸门：登录 + 角色 + 全局开关。
func (s *Service) requireWriter(ctx context.Context) (identity.User, error) {
	actor, ok := httpapi.UserFrom(ctx)
	if !ok {
		return identity.User{}, apperr.Unauthorized("请先登录")
	}
	if !actor.Role.CanWrite() {
		return identity.User{}, apperr.Forbidden("只有管理员或运维可以发起发布类操作")
	}
	if !s.writeEnabled(ctx) {
		return identity.User{}, apperr.Conflict("助手发起变更的能力未开启：请管理员到「设置 → 智能助手」打开")
	}
	return actor, nil
}

// ── 提案生成 ────────────────────────────────────────────────

// newProposal 记录提案、登记到本次对话，并返回给模型的说明（不含令牌）。
func (s *Service) newProposal(ctx context.Context, view ActionProposal, note string, rec proposal) (string, error) {
	token, expiresAt, err := s.putProposal(rec)
	if err != nil {
		return "", err
	}
	view.Token = token
	view.Note = note
	view.ExpiresAt = expiresAt.Format(time.RFC3339)
	appendProposal(ctx, view)

	// 返回给模型的内容不含令牌：令牌只走 ChatResponse.actions 给前端。
	return marshal(map[string]any{
		"proposal": map[string]any{
			"type": view.Type, "service": view.Service, "env": view.Env,
			"version": view.Version, "releaseId": view.ReleaseID, "note": view.Note,
		},
		"instruction": "提案已生成，必须等用户点击卡片上的「确认执行」才会真正下发。请简要复述参数并提醒用户确认，不要说已经执行完成。",
	})
}

func (s *Service) prepareRelease(ctx context.Context, args json.RawMessage) (string, error) {
	actor, err := s.requireWriter(ctx)
	if err != nil {
		return "", err
	}
	var in struct {
		ServiceID string `json:"serviceId"`
		Env       string `json:"env"`
		Version   string `json:"version"`
		Branch    string `json:"branch"`
	}
	decodeArgs(args, &in)

	svc, err := s.findService(ctx, in.ServiceID)
	if err != nil {
		return "", err
	}
	env, err := normalizeEnv(in.Env)
	if err != nil {
		return "", err
	}
	if !strings.EqualFold(strings.TrimSpace(svc.DeployMode), "ansible") {
		return "", fmt.Errorf("服务 %s 的部署方式是 %s，助手只支持虚拟机发布；K8s 发布请到发布页面操作", svc.Name, svc.DeployMode)
	}
	if err := requireEnvTarget(svc, env); err != nil {
		return "", err
	}

	version := strings.TrimSpace(in.Version)
	branch := strings.TrimSpace(in.Branch)
	if branch == "" {
		branch = strings.TrimSpace(svc.DefaultBranch)
	}
	if branch == "" {
		branch = "master"
	}

	view := ActionProposal{
		Type: ActionRelease, Title: "提交发布单", Service: svc.Name, Env: env,
		Version: orAuto(version),
	}
	return s.newProposal(ctx, view,
		"提交后进入审批流程，审批通过才会执行",
		proposal{Type: ActionRelease, ActorID: actor.ID, ServiceID: svc.ID, Env: env, Version: version, Branch: branch})
}

func (s *Service) prepareQuickRelease(ctx context.Context, args json.RawMessage) (string, error) {
	actor, err := s.requireWriter(ctx)
	if err != nil {
		return "", err
	}
	var in struct {
		ServiceID string `json:"serviceId"`
		Env       string `json:"env"`
		Version   string `json:"version"`
	}
	decodeArgs(args, &in)

	svc, err := s.findService(ctx, in.ServiceID)
	if err != nil {
		return "", err
	}
	env, err := normalizeEnv(in.Env)
	if err != nil {
		return "", err
	}
	// 复用上一次的配置：没有历史发布时提前给出可读的提示，而不是等确认后才失败。
	latest, err := s.releases.Latest(ctx, svc.ID, env)
	if err != nil {
		return "", fmt.Errorf("服务 %s 在 %s 环境没有可复用的发布记录，请先用 prepare_release 新建一次发布", svc.Name, env)
	}

	version := strings.TrimSpace(in.Version)
	view := ActionProposal{
		Type: ActionQuickRelease, Title: "快速发布（复用上次配置）", Service: svc.Name, Env: env,
		Version: orAuto(version),
	}
	return s.newProposal(ctx, view,
		"沿用 "+latest.Version+" 的目标与镜像配置，提交后进入审批流程",
		proposal{Type: ActionQuickRelease, ActorID: actor.ID, ServiceID: svc.ID, Env: env, Version: version})
}

func (s *Service) prepareRollback(ctx context.Context, args json.RawMessage) (string, error) {
	actor, err := s.requireWriter(ctx)
	if err != nil {
		return "", err
	}
	var in struct {
		ReleaseID string `json:"releaseId"`
		Version   string `json:"version"`
	}
	decodeArgs(args, &in)

	src, err := s.findRelease(ctx, in.ReleaseID)
	if err != nil {
		return "", err
	}
	if src.Status != releases.StatusSuccess {
		return "", fmt.Errorf("只有成功状态的发布单可回滚，当前为 %s", src.Status)
	}
	if src.DryRun {
		return "", fmt.Errorf("发布单 %s 是预演单，不能作为回滚基线", src.Version)
	}
	if src.RollbackFrom != "" {
		return "", fmt.Errorf("发布单 %s 本身是回滚单，请选择一条原始发布单", src.Version)
	}

	toVersion := strings.TrimSpace(in.Version)
	display := toVersion
	if display == "" {
		// 不指定目标版本时，回滚到这条发布单自己的版本。
		display = src.Version
	}
	view := ActionProposal{
		Type: ActionRollback, Title: "回滚到历史版本", Service: src.ServiceName, Env: src.Env,
		Version: display, ReleaseID: src.ID,
	}
	return s.newProposal(ctx, view,
		"回滚是应急操作：确认后会立即下发执行，不走审批",
		proposal{Type: ActionRollback, ActorID: actor.ID, ServiceID: src.ServiceID, Env: src.Env, Version: toVersion, ReleaseID: src.ID})
}

func (s *Service) prepareCancel(ctx context.Context, args json.RawMessage) (string, error) {
	actor, err := s.requireWriter(ctx)
	if err != nil {
		return "", err
	}
	var in struct {
		ReleaseID string `json:"releaseId"`
	}
	decodeArgs(args, &in)

	src, err := s.findRelease(ctx, in.ReleaseID)
	if err != nil {
		return "", err
	}
	switch src.Status {
	case releases.StatusPendingApproval, releases.StatusApproved, releases.StatusDeploying:
		// 可取消
	default:
		return "", fmt.Errorf("当前状态 %s 不可取消", src.Status)
	}

	view := ActionProposal{
		Type: ActionCancel, Title: "取消发布单", Service: src.ServiceName, Env: src.Env,
		Version: src.Version, ReleaseID: src.ID,
	}
	return s.newProposal(ctx, view, "取消后该发布单不再执行，已完成的步骤不会回滚",
		proposal{Type: ActionCancel, ActorID: actor.ID, ServiceID: src.ServiceID, Env: src.Env, Version: src.Version, ReleaseID: src.ID})
}

func (s *Service) prepareRetry(ctx context.Context, args json.RawMessage) (string, error) {
	actor, err := s.requireWriter(ctx)
	if err != nil {
		return "", err
	}
	var in struct {
		ReleaseID string `json:"releaseId"`
	}
	decodeArgs(args, &in)

	src, err := s.findRelease(ctx, in.ReleaseID)
	if err != nil {
		return "", err
	}
	if src.Status != releases.StatusFailed && src.Status != releases.StatusCancelled {
		return "", fmt.Errorf("只有失败或已取消的发布单可重试，当前为 %s", src.Status)
	}

	view := ActionProposal{
		Type: ActionRetry, Title: "重试发布单", Service: src.ServiceName, Env: src.Env,
		Version: src.Version, ReleaseID: src.ID,
	}
	return s.newProposal(ctx, view, "重试不需要重新审批，确认后立即重新入队执行",
		proposal{Type: ActionRetry, ActorID: actor.ID, ServiceID: src.ServiceID, Env: src.Env, Version: src.Version, ReleaseID: src.ID})
}

// ── 执行 ────────────────────────────────────────────────────

// ExecuteAction 校验一次性令牌后调用 releases 服务真正下发。
func (s *Service) ExecuteAction(ctx context.Context, token string, actor identity.User) (ActionResult, error) {
	if !actor.Role.CanWrite() {
		return ActionResult{}, apperr.Forbidden("只有管理员或运维可以执行发布类操作")
	}
	if !s.writeEnabled(ctx) {
		return ActionResult{}, apperr.Conflict("助手发起变更的能力已关闭，请联系管理员")
	}
	rec, err := s.takeProposal(token, actor.ID)
	if err != nil {
		return ActionResult{}, err
	}

	var view releases.View
	switch rec.Type {
	case ActionRelease:
		view, err = s.releases.Create(ctx, releases.CreateInput{
			ServiceID: rec.ServiceID, Env: rec.Env, Version: rec.Version, Branch: rec.Branch,
		}, actor)
	case ActionQuickRelease:
		view, err = s.releases.RedeployByService(ctx, rec.ServiceID, rec.Env, releases.RedeployInput{
			Version: rec.Version,
		}, actor)
	case ActionRollback:
		view, err = s.releases.Rollback(ctx, rec.ReleaseID, releases.RollbackInput{ToVersion: rec.Version}, actor)
	case ActionCancel:
		view, err = s.releases.Cancel(ctx, rec.ReleaseID, actor)
	case ActionRetry:
		view, err = s.releases.Retry(ctx, rec.ReleaseID, actor)
	default:
		return ActionResult{}, apperr.Internal("未知的变更类型："+rec.Type, nil)
	}
	if err != nil {
		return ActionResult{}, err
	}

	result := ActionResult{
		Type: rec.Type, ReleaseID: view.ID, ServiceName: view.ServiceName,
		Env: view.Env, Version: view.Version, Status: view.Status,
		Message: actionMessage(rec.Type, view.Status),
	}
	s.recordAction(ctx, actor, rec, view)
	return result, nil
}

func actionMessage(action, status string) string {
	switch action {
	case ActionRelease, ActionQuickRelease:
		if status == releases.StatusPendingApproval {
			return "发布单已提交，等待审批"
		}
		return "发布单已创建并开始执行"
	case ActionRollback:
		return "已发起回滚，正在执行"
	case ActionCancel:
		return "发布单已取消"
	case ActionRetry:
		return "已重新投递执行"
	default:
		return "操作已提交"
	}
}

func (s *Service) recordAction(ctx context.Context, actor identity.User, rec proposal, view releases.View) {
	if s.audit == nil {
		return
	}
	detail := fmt.Sprintf("助手执行 %s：%s %s %s", rec.Type, view.ServiceName, view.Env, view.Version)
	if err := s.audit.Record(ctx, audit.Entry{
		ActorID: actor.ID, ActorName: actor.Name,
		Action: "assistant.action", TargetType: "release", TargetID: view.ID, Detail: detail,
	}); err != nil {
		s.log.Error("助手变更审计写入失败", "error", err)
	}
}

// ── 查询辅助 ────────────────────────────────────────────────

// findService 支持按 ID、名称或 key 定位服务，方便模型直接说服务名。
func (s *Service) findService(ctx context.Context, raw string) (catalog.ServiceView, error) {
	target := strings.TrimSpace(raw)
	if target == "" {
		return catalog.ServiceView{}, fmt.Errorf("请提供 serviceId（可先调用 list_services 查询）")
	}
	if view, err := s.catalog.Detail(ctx, target); err == nil {
		return view, nil
	}
	list, err := s.catalog.List(ctx)
	if err != nil {
		return catalog.ServiceView{}, fmt.Errorf("读取服务目录失败: %w", err)
	}
	for _, item := range list {
		if strings.EqualFold(item.Name, target) || strings.EqualFold(item.Key, target) {
			return item, nil
		}
	}
	return catalog.ServiceView{}, fmt.Errorf("未找到服务 %q（可先调用 list_services 查询）", target)
}

func (s *Service) findRelease(ctx context.Context, raw string) (releases.View, error) {
	target := strings.TrimSpace(raw)
	if target == "" {
		return releases.View{}, fmt.Errorf("请提供 releaseId（可先调用 list_recent_releases 查询）")
	}
	view, err := s.releases.Detail(ctx, target)
	if err != nil {
		return releases.View{}, fmt.Errorf("读取发布单 %s 失败: %w", target, err)
	}
	return view, nil
}

func normalizeEnv(raw string) (string, error) {
	env := strings.ToLower(strings.TrimSpace(raw))
	if !envPattern.MatchString(env) {
		return "", fmt.Errorf("环境名不合法：只能是 1-32 位小写字母、数字、下划线或短横线")
	}
	return env, nil
}

// envPattern 与发布模块的环境名校验保持一致：环境是自由命名（dev / qas / prd 等）。
var envPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// serviceEnvs 返回服务目录里已配置的环境名。
func serviceEnvs(svc catalog.ServiceView) []string {
	out := make([]string, 0, len(svc.Targets))
	for _, target := range svc.Targets {
		out = append(out, target.Env)
	}
	return out
}

// requireEnvTarget 确认服务确实配置了该环境，避免生成一个注定失败的提案。
func requireEnvTarget(svc catalog.ServiceView, env string) error {
	envs := serviceEnvs(svc)
	if len(envs) == 0 {
		return fmt.Errorf("服务 %s 还没有配置环境目标，请先到服务目录补全后再发布", svc.Name)
	}
	for _, item := range envs {
		if item == env {
			return nil
		}
	}
	return fmt.Errorf("服务 %s 未配置 %s 环境，可用环境：%s", svc.Name, env, strings.Join(envs, " / "))
}

func orAuto(version string) string {
	if strings.TrimSpace(version) == "" {
		return "自动生成"
	}
	return version
}

// ── 对话内的提案收集 ────────────────────────────────────────

type proposalSinkKey struct{}

// withProposalSink 把本次对话生成的提案收集起来，随 ChatResponse 返回给前端。
func withProposalSink(ctx context.Context) (context.Context, *[]ActionProposal) {
	sink := &[]ActionProposal{}
	return context.WithValue(ctx, proposalSinkKey{}, sink), sink
}

func appendProposal(ctx context.Context, view ActionProposal) {
	sink, ok := ctx.Value(proposalSinkKey{}).(*[]ActionProposal)
	if !ok || sink == nil {
		return
	}
	*sink = append(*sink, view)
}
