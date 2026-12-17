package toolchains

import (
	"context"
	"log/slog"
	"regexp"
	"strings"

	"github.com/google/uuid"

	"github.com/pcxx/ops-platform/internal/apperr"
	"github.com/pcxx/ops-platform/internal/clock"
	"github.com/pcxx/ops-platform/internal/identity"
	"github.com/pcxx/ops-platform/internal/modules/audit"
	"github.com/pcxx/ops-platform/internal/modules/releases"
)

// View 是构建工具链的对外表示。
type View struct {
	ID       string `json:"id"`
	Language string `json:"language"`
	Label    string `json:"label"`
	// Container 是该语言在 Pod agent 里的编译容器名。
	Container string `json:"container"`
	// Image 是编译容器镜像，可写完整地址或相对 Harbor 项目的短名。
	Image string `json:"image"`
	// CompileCmds 每行一条命令，与界面上的多行文本框一一对应。
	CompileCmds   string `json:"compileCmds"`
	BaseImage     string `json:"baseImage"`
	CacheImage    string `json:"cacheImage"`
	ArtifactCheck string `json:"artifactCheck"`
	BuildNote     string `json:"buildNote"`
	Sort          int    `json:"sort"`
	Enabled       bool   `json:"enabled"`
	CreatedAt     string `json:"createdAt"`
	UpdatedAt     string `json:"updatedAt"`
}

// Input 是新建 / 修改工具链的入参。整条覆盖：这是一个「填一条配置」的表单，
// 不需要 PATCH 语义（字段少、同屏可见，整条提交更不容易出现半套配置）。
type Input struct {
	Language      string `json:"language"`
	Label         string `json:"label"`
	Container     string `json:"container"`
	Image         string `json:"image"`
	CompileCmds   string `json:"compileCmds"`
	BaseImage     string `json:"baseImage"`
	CacheImage    string `json:"cacheImage"`
	ArtifactCheck string `json:"artifactCheck"`
	BuildNote     string `json:"buildNote"`
	Sort          int    `json:"sort"`
	// Enabled 不传时默认启用：新建的配置要是默认停用，用户会以为没保存上。
	Enabled *bool `json:"enabled"`
}

type Service struct {
	repo  *Repository
	audit *audit.Repository
	log   *slog.Logger
}

func NewService(repo *Repository, auditRepo *audit.Repository, log *slog.Logger) *Service {
	return &Service{repo: repo, audit: auditRepo, log: log}
}

// languagePattern 与 services.runtime 的取值范围保持一致：
// 语言标识会被写进服务目录，也会出现在构建 Pod 的容器名里，只允许小写标识符。
var languagePattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

// List 返回全部工具链（含停用项），供管理页编辑。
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

// Options 返回启用中的语言，供服务构建配置下拉使用。
func (s *Service) Options(ctx context.Context) ([]map[string]string, error) {
	rows, err := s.repo.List(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]string, 0, len(rows))
	for _, row := range rows {
		if !row.Enabled {
			continue
		}
		out = append(out, map[string]string{"value": row.Language, "label": row.Label})
	}
	return out, nil
}

// Refresh 把数据库里的配置整体刷进内存注册表。
//
// 启动时调用一次；之后每次增删改也调用，保证「改完立刻生效」，
// 不需要重启进程——版本调整本来就该是配置操作，不是发版操作。
func (s *Service) Refresh(ctx context.Context) error {
	rows, err := s.repo.List(ctx)
	if err != nil {
		return err
	}
	releases.SetToolchains(toReleases(rows))
	return nil
}

// Create 新增一条工具链并刷新注册表。
func (s *Service) Create(ctx context.Context, in Input, actor identity.User) (View, error) {
	row, err := s.normalize(in)
	if err != nil {
		return View{}, err
	}
	if existing, err := s.repo.FindByLanguage(ctx, row.Language); err != nil {
		return View{}, err
	} else if existing != nil {
		return View{}, apperr.Conflict("已存在语言 " + row.Language + " 的工具链，请直接编辑那一条")
	}

	now := clock.Now()
	row.ID, row.CreatedAt, row.UpdatedAt = uuid.NewString(), now, now
	if err := s.repo.Insert(ctx, row); err != nil {
		return View{}, err
	}
	if err := s.Refresh(ctx); err != nil {
		return View{}, err
	}
	s.record(ctx, actor, "toolchain.create", row.ID, "新增构建工具链 "+row.Language)
	return toView(row), nil
}

// Update 整条覆盖一条工具链并刷新注册表。
func (s *Service) Update(ctx context.Context, id string, in Input, actor identity.User) (View, error) {
	current, err := s.repo.FindByID(ctx, id)
	if err != nil {
		return View{}, err
	}
	if current == nil {
		return View{}, apperr.NotFound("构建工具链")
	}
	row, err := s.normalize(in)
	if err != nil {
		return View{}, err
	}
	if existing, err := s.repo.FindByLanguage(ctx, row.Language); err != nil {
		return View{}, err
	} else if existing != nil && existing.ID != id {
		return View{}, apperr.Conflict("语言 " + row.Language + " 已被另一条工具链占用")
	}

	row.ID = id
	row.CreatedAt = current.CreatedAt
	row.UpdatedAt = clock.Now()
	if err := s.repo.Update(ctx, row); err != nil {
		return View{}, err
	}
	if err := s.Refresh(ctx); err != nil {
		return View{}, err
	}
	s.record(ctx, actor, "toolchain.update", id, "更新构建工具链 "+row.Language)
	return toView(row), nil
}

// Delete 删除一条工具链。仍被服务引用时拒绝：那会让服务的发布在编译阶段失败。
func (s *Service) Delete(ctx context.Context, id string, actor identity.User) error {
	current, err := s.repo.FindByID(ctx, id)
	if err != nil {
		return err
	}
	if current == nil {
		return apperr.NotFound("构建工具链")
	}
	used, err := s.repo.ServicesUsing(ctx, current.Language)
	if err != nil {
		return err
	}
	if len(used) > 0 {
		return apperr.Conflict("还有服务在用这个语言（" + strings.Join(used, "、") + "），请先改掉它们的语言")
	}
	if err := s.repo.Delete(ctx, id); err != nil {
		return err
	}
	if err := s.Refresh(ctx); err != nil {
		return err
	}
	s.record(ctx, actor, "toolchain.delete", id, "删除构建工具链 "+current.Language)
	return nil
}

// normalize 校验并规范化入参。
func (s *Service) normalize(in Input) (Row, error) {
	language := strings.ToLower(strings.TrimSpace(in.Language))
	if language == "" {
		return Row{}, apperr.Validation("语言标识不能为空（如 java / node / java8）", nil)
	}
	if !languagePattern.MatchString(language) {
		return Row{}, apperr.Validation("语言标识只能用小写字母、数字、- 和 _，且以字母开头", nil)
	}
	image := strings.TrimSpace(in.Image)
	if image == "" {
		return Row{}, apperr.Validation("编译镜像不能为空：平台内构建要用它来跑编译命令", nil)
	}
	if len(image) > 512 {
		return Row{}, apperr.Validation("编译镜像地址过长", nil)
	}
	commands := strings.ReplaceAll(in.CompileCmds, "\r\n", "\n")
	commands = strings.ReplaceAll(commands, "\r", "\n")
	if len(commands) > 4096 {
		return Row{}, apperr.Validation("编译命令过长（超过 4096 字符）", nil)
	}

	label := strings.TrimSpace(in.Label)
	if label == "" {
		label = language
	}
	container := strings.ToLower(strings.TrimSpace(in.Container))
	if container == "" {
		container = language
	}
	if !languagePattern.MatchString(container) {
		return Row{}, apperr.Validation("容器名只能用小写字母、数字、- 和 _，且以字母开头", nil)
	}

	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	return Row{
		Language:      language,
		Label:         label,
		Container:     container,
		Image:         image,
		CompileCmds:   strings.TrimSpace(commands),
		BaseImage:     strings.TrimSpace(in.BaseImage),
		CacheImage:    strings.TrimSpace(in.CacheImage),
		ArtifactCheck: strings.TrimSpace(in.ArtifactCheck),
		BuildNote:     strings.TrimSpace(in.BuildNote),
		Sort:          in.Sort,
		Enabled:       enabled,
	}, nil
}

func (s *Service) record(ctx context.Context, actor identity.User, action, targetID, detail string) {
	if s.audit == nil {
		return
	}
	_ = s.audit.Record(ctx, audit.Entry{
		ActorID: actor.ID, ActorName: actor.Name, Action: action,
		TargetType: "toolchain", TargetID: targetID, Detail: detail,
	})
}

func toView(row Row) View {
	return View{
		ID: row.ID, Language: row.Language, Label: row.Label, Container: row.Container,
		Image: row.Image, CompileCmds: row.CompileCmds, BaseImage: row.BaseImage,
		CacheImage: row.CacheImage, ArtifactCheck: row.ArtifactCheck, BuildNote: row.BuildNote,
		Sort: row.Sort, Enabled: row.Enabled, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
	}
}

// toReleases 把库里的行转成渲染/构建用的 Toolchain。
//
// 转换只做一件事：把多行文本拆成命令列表。编译命令的语义（每行一条、
// 平台内构建用 && 串起来执行）由 releases 包统一解释，避免两处各拆一套。
func toReleases(rows []Row) []releases.Toolchain {
	out := make([]releases.Toolchain, 0, len(rows))
	for _, row := range rows {
		out = append(out, releases.Toolchain{
			ID: row.ID, Language: row.Language, Label: row.Label, Container: row.Container,
			Image: row.Image, CompileCmds: releases.SplitCommands(row.CompileCmds),
			ArtifactCheck: row.ArtifactCheck, BaseImage: row.BaseImage, CacheImage: row.CacheImage,
			BuildNote: row.BuildNote, Sort: row.Sort, Enabled: row.Enabled,
		})
	}
	return out
}
