package registries

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/pcxx/ops-platform/internal/apperr"
	"github.com/pcxx/ops-platform/internal/cryptox"
	"github.com/pcxx/ops-platform/internal/identity"
	"github.com/pcxx/ops-platform/internal/modules/audit"
)

const (
	KindDocker = "docker"
	KindHarbor = "harbor"
)

// View 是镜像仓库的对外表示：密码永不回传，只告诉前端「有没有配置」。
type View struct {
	ID            string  `json:"id"`
	Name          string  `json:"name"`
	Kind          string  `json:"kind"`
	URL           string  `json:"url"`
	Username      string  `json:"username"`
	Project       string  `json:"project"`
	ImagePrefix   string  `json:"imagePrefix"`
	HasCredential bool    `json:"hasCredential"`
	InsecureTLS   bool    `json:"insecureTls"`
	IsDefault     bool    `json:"isDefault"`
	Demo          bool    `json:"demo"`
	Enabled       bool    `json:"enabled"`
	LastStatus    string  `json:"lastStatus"`
	LastCheckedAt *string `json:"lastCheckedAt"`
	LastError     string  `json:"lastError"`
	CreatedAt     string  `json:"createdAt"`
}

type Input struct {
	Name        string
	Kind        string
	URL         string
	Username    string
	Password    string
	Project     string
	InsecureTLS bool
	Enabled     bool
}

type TestResult struct {
	OK        bool   `json:"ok"`
	Message   string `json:"message"`
	Version   string `json:"version"`
	LatencyMS int64  `json:"latencyMs"`
	CheckedAt string `json:"checkedAt"`
	Demo      bool   `json:"demo"`
}

// OptionItem 是发布表单下拉用的最小信息。
type OptionItem struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Kind        string `json:"kind"`
	Host        string `json:"host"`
	ImagePrefix string `json:"imagePrefix"`
	Demo        bool   `json:"demo"`
}

type OptionsView struct {
	Items       []OptionItem `json:"items"`
	DefaultID   string       `json:"defaultId"`
	DefaultName string       `json:"defaultName"`
	Demo        bool         `json:"demo"`
}

// ImageCheck 是发布流水线跳过构建时的镜像校验结果。
// Strict=true 表示「必须确认存在」，演示仓库与未绑定仓库不阻断发布但会明确提示。
type ImageCheck struct {
	Checked bool   `json:"checked"`
	Strict  bool   `json:"strict"`
	Found   bool   `json:"found"`
	Detail  string `json:"detail"`
}

type Service struct {
	repo   *Repository
	cipher *cryptox.Cipher
	audit  *audit.Repository
	log    *slog.Logger

	// 按仓库复用 Client：Client 既持有 HTTP 连接池，也缓存了 /v2/ 探测结果
	// 与按 scope 签发的 token。每次操作都新建会把这些缓存全部丢掉。
	clientMu sync.Mutex
	clients  map[string]registryClientEntry
}

type registryClientFingerprint struct {
	url         string
	kind        string
	project     string
	username    string
	password    string
	demo        bool
	insecureTLS bool
}

type registryClientEntry struct {
	fingerprint registryClientFingerprint
	client      *Client
}

func NewService(repo *Repository, cipher *cryptox.Cipher, auditRepo *audit.Repository, log *slog.Logger) *Service {
	return &Service{
		repo: repo, cipher: cipher, audit: auditRepo, log: log,
		clients: make(map[string]registryClientEntry),
	}
}

func (s *Service) List(ctx context.Context) ([]View, error) {
	rows, err := s.repo.List(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]View, 0, len(rows))
	for _, row := range rows {
		out = append(out, toView(row))
	}
	return out, nil
}

// Options 给发布表单提供镜像来源下拉，并把默认仓库放到第一位。
func (s *Service) Options(ctx context.Context) (OptionsView, error) {
	rows, err := s.repo.List(ctx)
	if err != nil {
		return OptionsView{}, err
	}
	view := OptionsView{Items: []OptionItem{}}
	for _, row := range rows {
		if !row.Enabled {
			continue
		}
		view.Items = append(view.Items, OptionItem{
			ID: row.ID, Name: row.Name, Kind: row.Kind, Host: row.Host(),
			ImagePrefix: imagePrefix(row), Demo: row.Demo,
		})
	}
	if def, err := s.repo.FindDefault(ctx); err == nil && def != nil {
		view.DefaultID, view.DefaultName, view.Demo = def.ID, def.Name, def.Demo
	}
	return view, nil
}

func (s *Service) Create(ctx context.Context, in Input, actor identity.User) (View, error) {
	in.Name = strings.TrimSpace(in.Name)
	in.URL = strings.TrimRight(strings.TrimSpace(in.URL), "/")
	in.Kind = defaultString(in.Kind, KindDocker)
	in.Project = strings.Trim(strings.TrimSpace(in.Project), "/")
	if in.Name == "" {
		return View{}, apperr.Validation("仓库名称不能为空", nil)
	}
	if len(in.Name) > 64 {
		return View{}, apperr.Validation("仓库名称不能超过 64 个字符", nil)
	}
	if in.Kind != KindDocker && in.Kind != KindHarbor {
		return View{}, apperr.Validation("仓库类型只能是 docker 或 harbor", nil)
	}
	if in.URL == "" {
		return View{}, apperr.Validation("仓库地址不能为空", nil)
	}
	if strings.HasPrefix(strings.ToLower(in.URL), "javascript:") {
		return View{}, apperr.Validation("仓库地址不合法", nil)
	}

	password, err := s.cipher.Encrypt(strings.TrimSpace(in.Password))
	if err != nil {
		return View{}, apperr.Internal("加密仓库凭据失败", err)
	}
	row := Row{
		ID: uuid.NewString(), Name: in.Name, Kind: in.Kind, URL: in.URL,
		Username: strings.TrimSpace(in.Username), Password: password, Project: in.Project,
		InsecureTLS: in.InsecureTLS, Enabled: in.Enabled,
	}
	// 地址先做一次解析校验，别等测试连接时才发现填错。
	if _, err := s.client(row); err != nil {
		return View{}, apperr.Validation("仓库地址不合法: "+err.Error(), nil)
	}
	// 平台自带的演示仓库不该一直是默认：第一次录入真实仓库时自动交接。
	def, err := s.repo.FindDefault(ctx)
	if err != nil {
		return View{}, err
	}
	row.IsDefault = def == nil || def.Demo

	if err := s.repo.Insert(ctx, row); err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return View{}, apperr.Conflict("已存在同名镜像仓库：" + row.Name)
		}
		return View{}, err
	}
	if row.IsDefault {
		if err := s.repo.SetDefault(ctx, row.ID); err != nil {
			return View{}, err
		}
	}
	s.record(ctx, actor, "registry.create", row.ID, "新增镜像仓库 "+row.Name+"（"+row.URL+"）")
	created, _ := s.repo.FindByID(ctx, row.ID)
	if created == nil {
		return View{}, apperr.Internal("读取新建仓库失败", nil)
	}
	return toView(*created), nil
}

func (s *Service) Update(ctx context.Context, id string, in Input, actor identity.User) (View, error) {
	row, err := s.mustFind(ctx, id)
	if err != nil {
		return View{}, err
	}
	in.Name = strings.TrimSpace(in.Name)
	in.URL = strings.TrimRight(strings.TrimSpace(in.URL), "/")
	in.Kind = defaultString(in.Kind, KindDocker)
	in.Project = strings.Trim(strings.TrimSpace(in.Project), "/")
	if in.Name == "" || in.URL == "" {
		return View{}, apperr.Validation("仓库名称与地址不能为空", nil)
	}
	if in.Kind != KindDocker && in.Kind != KindHarbor {
		return View{}, apperr.Validation("仓库类型只能是 docker 或 harbor", nil)
	}

	row.Name, row.Kind, row.URL = in.Name, in.Kind, in.URL
	row.Username = strings.TrimSpace(in.Username)
	row.Project = in.Project
	row.InsecureTLS = in.InsecureTLS
	row.Enabled = in.Enabled
	// 与 SSH 密码、集成 Token 保持同一约定：留空即不修改。
	if strings.TrimSpace(in.Password) != "" {
		row.Password, err = s.cipher.Encrypt(strings.TrimSpace(in.Password))
		if err != nil {
			return View{}, apperr.Internal("加密仓库凭据失败", err)
		}
	}
	if _, err := s.client(row); err != nil {
		return View{}, apperr.Validation("仓库地址不合法: "+err.Error(), nil)
	}
	if err := s.repo.Update(ctx, row); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return View{}, apperr.NotFound("镜像仓库")
		}
		return View{}, err
	}
	s.record(ctx, actor, "registry.update", id, "更新镜像仓库 "+row.Name)
	updated, _ := s.repo.FindByID(ctx, id)
	if updated == nil {
		return View{}, apperr.Internal("读取更新后的仓库失败", nil)
	}
	return toView(*updated), nil
}

func (s *Service) Delete(ctx context.Context, id string, actor identity.User) error {
	row, err := s.mustFind(ctx, id)
	if err != nil {
		return err
	}
	if err := s.repo.Delete(ctx, id); err != nil {
		return err
	}
	s.clientMu.Lock()
	delete(s.clients, id)
	s.clientMu.Unlock()
	// 删掉默认仓库后必须补一个默认，否则发布表单会失去镜像来源。
	if row.IsDefault {
		if next, err := s.repo.FindDefault(ctx); err == nil && next != nil {
			_ = s.repo.SetDefault(ctx, next.ID)
		}
	}
	s.record(ctx, actor, "registry.delete", id, "删除镜像仓库 "+row.Name)
	return nil
}

func (s *Service) SetDefault(ctx context.Context, id string, actor identity.User) error {
	row, err := s.mustFind(ctx, id)
	if err != nil {
		return err
	}
	if err := s.repo.SetDefault(ctx, id); err != nil {
		return err
	}
	s.record(ctx, actor, "registry.default", id, "设为默认镜像仓库："+row.Name)
	return nil
}

func (s *Service) Test(ctx context.Context, id string) (TestResult, error) {
	row, err := s.mustFind(ctx, id)
	if err != nil {
		return TestResult{}, err
	}
	start := time.Now()
	result := TestResult{
		CheckedAt: time.Now().UTC().Format("2006-01-02T15:04:05.000Z"),
		Demo:      row.Demo,
	}
	client, err := s.client(row)
	if err == nil {
		result.Version, err = client.Ping(ctx)
	}
	result.LatencyMS = time.Since(start).Milliseconds()
	if err != nil {
		_ = s.repo.MarkProbe(ctx, id, "failed", err.Error())
		result.Message = err.Error()
		return result, nil
	}
	_ = s.repo.MarkProbe(ctx, id, "ok", "")
	result.OK = true
	result.Message = "镜像仓库连接正常"
	if row.Demo {
		result.Message = "演示仓库：未连接外部系统，镜像与 tag 为示例数据"
	}
	return result, nil
}

// Images 列出镜像（keyword 为空返回全部，最多 500 个）。
func (s *Service) Images(ctx context.Context, id, keyword string) ([]ImageItem, error) {
	row, err := s.mustFind(ctx, id)
	if err != nil {
		return nil, err
	}
	client, err := s.client(row)
	if err != nil {
		return nil, apperr.Upstream("连接镜像仓库失败", err)
	}
	items, err := client.Images(ctx)
	if err != nil {
		return nil, apperr.Upstream("读取镜像列表失败："+err.Error(), err)
	}
	if keyword = strings.TrimSpace(strings.ToLower(keyword)); keyword != "" {
		filtered := make([]ImageItem, 0, len(items))
		for _, item := range items {
			if strings.Contains(strings.ToLower(item.Name), keyword) {
				filtered = append(filtered, item)
			}
		}
		items = filtered
	}
	if len(items) > 500 {
		items = items[:500]
	}
	return items, nil
}

func (s *Service) Tags(ctx context.Context, id, repo string) ([]TagItem, error) {
	row, err := s.mustFind(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := validateRepo(repo); err != nil {
		return nil, apperr.Validation(err.Error(), nil)
	}
	client, err := s.client(row)
	if err != nil {
		return nil, apperr.Upstream("连接镜像仓库失败", err)
	}
	items, err := client.Tags(ctx, repo)
	if err != nil {
		return nil, apperr.Upstream("读取镜像 tag 失败："+err.Error(), err)
	}
	return items, nil
}

// ImageRepoFor 返回「域名/项目/服务名」，供发布表单自动生成镜像地址。
func (s *Service) ImageRepoFor(ctx context.Context, id, serviceKey string) (string, error) {
	row, err := s.mustFind(ctx, id)
	if err != nil {
		return "", err
	}
	return row.ImageRepo(serviceKey), nil
}

// VerifyImage 给「跳过构建」的发布流水线校验制品是否真的在仓库里。
//
// 只有显式绑定了真实仓库才做严格校验：历史发布单没有 registry_id，
// 不能因为没配仓库就让一键发布莫名失败；演示仓库也只给提示不阻断。
func (s *Service) VerifyImage(ctx context.Context, registryID, image string) (ImageCheck, error) {
	if strings.TrimSpace(registryID) == "" {
		return ImageCheck{Detail: "未绑定镜像仓库，跳过远端 tag 校验"}, nil
	}
	row, err := s.repo.FindByID(ctx, registryID)
	if err != nil {
		return ImageCheck{}, err
	}
	if row == nil {
		return ImageCheck{Checked: true, Strict: true, Detail: "绑定的镜像仓库已不存在，请重新选择"}, nil
	}
	if row.Demo {
		return ImageCheck{Detail: "演示仓库：镜像 tag 为示例数据，未做真实校验"}, nil
	}
	repo, tag := splitImage(image)
	if repo == "" || tag == "" {
		return ImageCheck{Checked: true, Strict: true, Detail: "镜像地址不合法：" + image}, nil
	}
	// Registry V2 的 tags/list 用的是不含域名的仓库名，且必须属于当前绑定的仓库，
	// 否则「在 A 仓库里查 B 仓库的镜像」会永远查不到，还会给出误导性的失败原因。
	expectedHost := row.Host()
	actualHost := repo
	if slash := strings.Index(repo, "/"); slash > 0 {
		actualHost = repo[:slash]
	}
	if actualHost != expectedHost {
		return ImageCheck{
			Checked: true, Strict: true,
			Detail: fmt.Sprintf("镜像 %s 不属于仓库 %s（%s），请检查镜像地址", image, row.Name, expectedHost),
		}, nil
	}
	repo = strings.TrimPrefix(repo, expectedHost+"/")
	client, err := s.client(*row)
	if err != nil {
		return ImageCheck{}, err
	}
	found, err := client.HasTag(ctx, repo, tag)
	if err != nil {
		return ImageCheck{Checked: true, Strict: true, Detail: "读取镜像 tag 失败：" + err.Error()}, nil
	}
	detail := fmt.Sprintf("已在 %s 确认 %s:%s", row.Name, repo, tag)
	if !found {
		detail = fmt.Sprintf("镜像 %s:%s 在 %s 中不存在", repo, tag, row.Name)
	}
	return ImageCheck{Checked: true, Strict: true, Found: found, Detail: detail}, nil
}

// splitImage 从完整镜像地址拆出 repo 与 tag。
// 端口冒号（host:5000/xxx）后面还有斜杠，因此只在最后一段里找冒号。
func splitImage(image string) (string, string) {
	image = strings.TrimSpace(image)
	lastSlash := strings.LastIndex(image, "/")
	colon := strings.LastIndex(image, ":")
	if colon <= lastSlash || colon == len(image)-1 {
		return "", ""
	}
	return image[:colon], image[colon+1:]
}

func (s *Service) client(row Row) (*Client, error) {
	fingerprint := registryClientFingerprint{
		url: row.URL, kind: row.Kind, project: row.Project,
		username: row.Username, password: row.Password,
		demo: row.Demo, insecureTLS: row.InsecureTLS,
	}
	if row.ID != "" {
		s.clientMu.Lock()
		entry, ok := s.clients[row.ID]
		s.clientMu.Unlock()
		if ok && entry.fingerprint == fingerprint {
			return entry.client, nil
		}
	}

	password, err := s.cipher.Decrypt(row.Password)
	if err != nil {
		return nil, err
	}
	client, err := NewClient(row, password)
	if err != nil {
		return nil, err
	}
	if row.ID != "" {
		s.clientMu.Lock()
		s.clients[row.ID] = registryClientEntry{fingerprint: fingerprint, client: client}
		s.clientMu.Unlock()
	}
	return client, nil
}

func (s *Service) mustFind(ctx context.Context, id string) (Row, error) {
	row, err := s.repo.FindByID(ctx, id)
	if err != nil {
		return Row{}, err
	}
	if row == nil {
		return Row{}, apperr.NotFound("镜像仓库")
	}
	return *row, nil
}

// PushCredential 返回某仓库的推送凭据（明文），供平台内构建引擎推镜像用。
// 只供内部构建链路调用，绝不通过 HTTP 暴露。registryID 为空时返回零值（不阻断）。
type PushCredential struct {
	Host     string
	Username string
	Password string
	Insecure bool
	Kind     string // docker / harbor，决定镜像地址是否需要「项目/镜像名」两级路径
	Project  string // Harbor 项目名，用于校验镜像地址
}

func (s *Service) PushCredential(ctx context.Context, registryID string) (PushCredential, error) {
	if strings.TrimSpace(registryID) == "" {
		return PushCredential{}, nil
	}
	row, err := s.mustFind(ctx, registryID)
	if err != nil {
		return PushCredential{}, err
	}
	if row.Demo {
		return PushCredential{}, nil
	}
	password, err := s.cipher.Decrypt(row.Password)
	if err != nil {
		return PushCredential{}, err
	}
	return PushCredential{
		Host:     row.Host(),
		Username: row.Username,
		Password: password,
		Insecure: row.InsecureTLS,
		Kind:     row.Kind,
		Project:  row.Project,
	}, nil
}

// PushCredentialFor 解析这次构建实际该用的推送凭据。
//
// registryID 为空、指向演示仓库、或指向已被删除的仓库时，回落到底层默认仓库：
// 演示仓库不连真实 registry，照着它推送只会以匿名身份被 401 拒绝，
// 而镜像地址又确实落在默认仓库上（历史发布单、演示仓库模板都可能是这种状态）。
// 镜像不属于默认仓库域时不注入，避免把凭据发给别的 registry。
func (s *Service) PushCredentialFor(ctx context.Context, registryID, image string) (PushCredential, error) {
	cred, err := s.PushCredential(ctx, registryID)
	if err == nil && (cred.Username != "" || cred.Password != "") {
		return cred, nil
	}
	def, defErr := s.repo.FindDefault(ctx)
	if defErr != nil || def == nil || def.Demo {
		// 没有可用的真实默认仓库：把原始结果交回去（registry 不存在时 err 非空）。
		return cred, err
	}
	if image != "" && !strings.HasPrefix(image, def.Host()+"/") {
		return cred, nil
	}
	password, decErr := s.cipher.Decrypt(def.Password)
	if decErr != nil {
		return PushCredential{}, decErr
	}

	return PushCredential{
		Host:     def.Host(),
		Username: def.Username,
		Password: password,
		Insecure: def.InsecureTLS,
		Kind:     def.Kind,
		Project:  def.Project,
	}, nil
}

func (s *Service) record(ctx context.Context, actor identity.User, action, targetID, detail string) {
	if s.audit == nil {
		return
	}
	_ = s.audit.Record(ctx, audit.Entry{
		ActorID: actor.ID, ActorName: actor.Name, Action: action,
		TargetType: "registry", TargetID: targetID, Detail: detail,
	})
}

func imagePrefix(row Row) string {
	if p := strings.TrimSpace(row.Project); p != "" {
		return strings.TrimSuffix(row.ImageRepo(""), "/") + "/"
	}
	return strings.TrimSuffix(row.ImageRepo(""), "/")
}

func defaultString(value, fallback string) string {
	if strings.TrimSpace(value) == "" {
		return fallback
	}
	return value
}

func toView(r Row) View {
	return View{
		ID: r.ID, Name: r.Name, Kind: r.Kind, URL: r.URL, Username: r.Username,
		Project: r.Project, ImagePrefix: imagePrefix(r),
		HasCredential: r.Password != "", InsecureTLS: r.InsecureTLS,
		IsDefault: r.IsDefault, Demo: r.Demo, Enabled: r.Enabled,
		LastStatus: r.LastStatus, LastCheckedAt: r.LastCheckedAt,
		LastError: r.LastError, CreatedAt: r.CreatedAt,
	}
}
