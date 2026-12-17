package catalog

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"regexp"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/pcxx/ops-platform/internal/apperr"
	"github.com/pcxx/ops-platform/internal/clock"
	"github.com/pcxx/ops-platform/internal/cryptox"
	"github.com/pcxx/ops-platform/internal/gitaccess"
	"github.com/pcxx/ops-platform/internal/identity"
)

// TargetView 是发布目标的对外表示。
type TargetView struct {
	Env          string `json:"env"`
	AnsibleGroup string `json:"ansibleGroup"`
	Port         int    `json:"port"`
	Replicas     int    `json:"replicas"`
}

// K8sTargetView 是服务最近一次成功 K8s 发布的目标，
// 让服务目录卡片不用点进发布记录就能看到发到了哪个集群/命名空间/工作负载。
type K8sTargetView struct {
	ClusterID   string `json:"clusterId"`
	ClusterName string `json:"clusterName"`
	Namespace   string `json:"namespace"`
	Deployment  string `json:"deployment"`
	Workload    string `json:"workloadKind"`
	// ImageRepo 是这次发布配的镜像仓库（不含 tag），供脚本预览拼出真实地址。
	ImageRepo string `json:"imageRepo"`
}

// ServiceView 是服务的对外表示。
type ServiceView struct {
	ID             string `json:"id"`
	Key            string `json:"key"`
	Name           string `json:"name"`
	Owner          string `json:"owner"`
	RepoURL        string `json:"repoUrl"`
	JenkinsJob     string `json:"jenkinsJob"`
	Runtime        string `json:"runtime"`
	DeployMode     string `json:"deployMode"`
	ArtifactType   string `json:"artifactType"`
	HealthCheckURL string `json:"healthCheckUrl"`
	// 平台内构建配置（不依赖外部 Jenkins）。
	DefaultBranch  string `json:"defaultBranch"`
	DockerfilePath string `json:"dockerfilePath"`
	BuildArgs      string `json:"buildArgs"`
	HasGitCred     bool   `json:"hasGitCred"` // 是否已配置 git 访问凭据（凭据本身不回传）
	// 构建工具链的服务级覆盖，空串表示沿用「构建工具链」页面里的默认值。
	BuildImage     string       `json:"buildImage"`
	BuildCommands  string       `json:"buildCommands"`
	BuildBaseImage string       `json:"buildBaseImage"`
	Targets        []TargetView `json:"targets"`
	// K8sTarget 只在服务有过成功的 K8s 发布时才有值；纯虚拟机服务为 null。
	K8sTarget *K8sTargetView `json:"k8sTarget,omitempty"`
	// LastTargetType 是最近一次真实发布的目标类型（k8s / vm），没有发布历史时为空。
	// 卡片按它展示真实的部署方式，而不是历史遗留的默认值。
	LastTargetType string `json:"lastTargetType,omitempty"`
}

type Service struct {
	repo   *Repository
	cipher *cryptox.Cipher
	// languageValidator 由组装根注入（releases.ValidLanguage）：
	// 可用语言来自「构建工具链」页面维护的配置，不再写死在 catalog 里。
	languageValidator func(string) bool
}

func NewService(repo *Repository, cipher *cryptox.Cipher) *Service {
	return &Service{repo: repo, cipher: cipher}
}

// SetLanguageValidator 注入语言校验函数。未注入时退回内置清单，保证单测不依赖外部模块。
func (s *Service) SetLanguageValidator(fn func(string) bool) {
	s.languageValidator = fn
}

// List 返回全部服务及其环境目标。
func (s *Service) List(ctx context.Context) ([]ServiceView, error) {
	rows, err := s.repo.List(ctx)
	if err != nil {
		return nil, err
	}
	targets, err := s.repo.AllTargets(ctx)
	if err != nil {
		return nil, err
	}
	k8sTargets, err := s.repo.LatestTargets(ctx)
	if err != nil {
		return nil, err
	}

	grouped := make(map[string][]TargetView, len(rows))
	for _, t := range targets {
		grouped[t.ServiceID] = append(grouped[t.ServiceID], TargetView{
			Env:          t.Env,
			AnsibleGroup: t.AnsibleGroup,
			Port:         t.Port,
			Replicas:     t.Replicas,
		})
	}

	out := make([]ServiceView, 0, len(rows))
	for _, row := range rows {
		view := toView(row)
		if list, ok := grouped[row.ID]; ok {
			view.Targets = list
		} else {
			// 返回空数组而不是 null：前端 target.map() 遇到 null 会直接崩。
			view.Targets = []TargetView{}
		}
		if t, ok := k8sTargets[row.ID]; ok {
			view.LastTargetType = t.TargetType
			if t.TargetType == targetTypeK8s {
				view.K8sTarget = &K8sTargetView{
					ClusterID: t.ClusterID, ClusterName: t.ClusterName,
					Namespace: t.Namespace, Deployment: t.Deployment, Workload: t.Workload,
					ImageRepo: t.ImageRepo,
				}
			}
		}
		out = append(out, view)
	}
	return out, nil
}

// SetDeployMode 在发布成功后把服务的部署方式同步为最近一次成功发布的目标类型。
// 只接受 k8s / ansible 两种取值，避免脏数据写进服务目录。
func (s *Service) SetDeployMode(ctx context.Context, id, mode string) error {
	switch mode {
	case "k8s", "ansible":
	default:
		return apperr.Validation("部署方式只能是 k8s 或 ansible", nil)
	}
	return s.repo.SetDeployMode(ctx, id, mode)
}

// Detail 返回单个服务。
func (s *Service) Detail(ctx context.Context, id string) (ServiceView, error) {
	row, err := s.repo.FindByID(ctx, id)
	if err != nil {
		return ServiceView{}, err
	}
	if row == nil {
		return ServiceView{}, apperr.NotFound("服务")
	}
	targets, err := s.repo.AllTargets(ctx)
	if err != nil {
		return ServiceView{}, err
	}
	view := toView(*row)
	view.Targets = []TargetView{}
	for _, t := range targets {
		if t.ServiceID == row.ID {
			view.Targets = append(view.Targets, TargetView{
				Env:          t.Env,
				AnsibleGroup: t.AnsibleGroup,
				Port:         t.Port,
				Replicas:     t.Replicas,
			})
		}
	}
	return view, nil
}

// CreateInput 是「新建服务」的入参。发布弹窗里允许直接输入服务名，
// 前端会先建目录实体再建发布单，保证每次发布都有可追溯的服务。
type CreateInput struct {
	Name          string `json:"name"`
	Key           string `json:"key"`
	Owner         string `json:"owner"`
	Runtime       string `json:"runtime"`
	DeployMode    string `json:"deployMode"`
	ArtifactType  string `json:"artifactType"`
	RepoURL       string `json:"repoUrl"`
	DefaultBranch string `json:"defaultBranch"`
}

// Create 新增服务并返回视图。
//
// 服务标识（key）可以省略：由名称推导出小写短横线格式；中文等无法直接推导的
// 名称退化为 svc-<随机串>。同名 / 同 key 的已有服务直接复用，避免重复建目录。
func (s *Service) Create(ctx context.Context, in CreateInput, actor identity.User) (ServiceView, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return ServiceView{}, apperr.Validation("服务名称不能为空", nil)
	}
	if len([]rune(name)) > 80 {
		return ServiceView{}, apperr.Validation("服务名称不能超过 80 个字符", nil)
	}

	key := normalizeServiceKey(strings.TrimSpace(in.Key))
	if key == "" {
		key = normalizeServiceKey(name)
	}
	if key == "" {
		key = "svc-" + randomKeySuffix()
	}

	// key 是唯一键：同名服务直接返回已有实体，不同名但推导出同一个 key 时加序号。
	base := key
	for i := 2; ; i++ {
		existing, err := s.repo.FindByKey(ctx, key)
		if err != nil {
			return ServiceView{}, err
		}
		if existing == nil {
			break
		}
		if existing.Name == name {
			return s.Detail(ctx, existing.ID)
		}
		if i > 50 {
			return ServiceView{}, apperr.Validation("服务标识冲突过多，请换一个名称", nil)
		}
		key = base + "-" + strconv.Itoa(i)
	}

	owner := strings.TrimSpace(in.Owner)
	if owner == "" {
		owner = strings.TrimSpace(actor.Name)
	}
	if owner == "" {
		owner = actor.Email
	}
	runtime := strings.TrimSpace(in.Runtime)
	if runtime == "" {
		runtime = "java"
	}
	deployMode := strings.TrimSpace(in.DeployMode)
	if deployMode == "" {
		deployMode = "ansible"
	}
	artifactType := strings.TrimSpace(in.ArtifactType)
	switch artifactType {
	case "":
		artifactType = "image"
	case "image", "jar", "war":
	default:
		return ServiceView{}, apperr.Validation("制品类型只能是 image / jar / war", nil)
	}
	repoURL := strings.TrimSpace(in.RepoURL)
	if err := validateRepoURL(repoURL); err != nil {
		return ServiceView{}, err
	}
	defaultBranch := strings.TrimSpace(in.DefaultBranch)
	if defaultBranch == "" {
		defaultBranch = "master"
	}

	row := ServiceRow{
		ID: uuid.NewString(), Key: key, Name: name, Owner: owner,
		JenkinsJob: key, Runtime: runtime, DeployMode: deployMode,
		ArtifactType: artifactType, RepoURL: repoURL, DefaultBranch: defaultBranch,
		BuildArgs: "[]", CreatedAt: clock.Now(),
	}
	if err := s.repo.Insert(ctx, row); err != nil {
		return ServiceView{}, err
	}
	return s.Detail(ctx, row.ID)
}

// TargetInput 是「服务环境目标」的编辑入参。
// 环境目标决定虚拟机发布去哪个主机组；K8s 发布不用它，但保留同一条目便于统一展示。
type TargetInput struct {
	Env          string `json:"env"`
	AnsibleGroup string `json:"ansibleGroup"`
	Port         int    `json:"port"`
	Replicas     int    `json:"replicas"`
}

var envPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

func validEnv(env string) bool {
	return envPattern.MatchString(strings.ToLower(strings.TrimSpace(env)))
}

// SetTargets 覆盖服务的环境目标。空列表表示清空。
func (s *Service) SetTargets(ctx context.Context, id string, in []TargetInput) (ServiceView, error) {
	if _, err := s.MustFind(ctx, id); err != nil {
		return ServiceView{}, err
	}
	seen := make(map[string]bool, len(in))
	rows := make([]TargetRow, 0, len(in))
	for _, t := range in {
		env := strings.TrimSpace(t.Env)
		if !validEnv(env) {
			return ServiceView{}, apperr.Validation("环境只能是 prod / staging / test", nil)
		}
		if seen[env] {
			return ServiceView{}, apperr.Validation("环境不能重复选", nil)
		}
		seen[env] = true
		port := t.Port
		if port == 0 {
			port = 8080
		}
		if port < 1 || port > 65535 {
			return ServiceView{}, apperr.Validation("端口必须在 1-65535 之间", nil)
		}
		replicas := t.Replicas
		if replicas <= 0 {
			replicas = 1
		}
		rows = append(rows, TargetRow{
			ID: uuid.NewString(), ServiceID: id, Env: env,
			AnsibleGroup: strings.TrimSpace(t.AnsibleGroup), Port: port, Replicas: replicas,
		})
	}
	if err := s.repo.ReplaceTargets(ctx, id, rows); err != nil {
		return ServiceView{}, err
	}
	return s.Detail(ctx, id)
}

// normalizeServiceKey 只保留 [a-z0-9-]，其余字符当分隔符。
func normalizeServiceKey(raw string) string {
	var b strings.Builder
	lastDash := true
	for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			lastDash = false
		case !lastDash:
			b.WriteByte('-')
			lastDash = true
		}
		if b.Len() >= 60 {
			break
		}
	}
	return strings.Trim(b.String(), "-")
}

func randomKeySuffix() string {
	buf := make([]byte, 4)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}

// Delete 删除服务目录条目及其发布历史。
// 有进行中的发布时拒绝删除：runner 正在用这条服务单，
// 删掉会让它在半路失去服务 / 环境目标，日志也无法回写。
func (s *Service) Delete(ctx context.Context, id string) error {
	if _, err := s.MustFind(ctx, id); err != nil {
		return err
	}
	active, err := s.repo.HasActiveReleases(ctx, id)
	if err != nil {
		return err
	}
	if active {
		return apperr.Conflict("该服务有进行中的发布单，请等待完成或取消后再删除")
	}
	return s.repo.Delete(ctx, id)
}

// MustFind 供其它模块使用：不存在直接返回业务错误，省掉重复判断。
func (s *Service) MustFind(ctx context.Context, id string) (ServiceRow, error) {
	row, err := s.repo.FindByID(ctx, id)
	if err != nil {
		return ServiceRow{}, err
	}
	if row == nil {
		return ServiceRow{}, apperr.NotFound("服务")
	}
	return *row, nil
}

// Find 按 ID、key 或名称解析服务。流水线步骤的参数允许直接写服务名，
// 这样 YAML / 可视化编辑器里不必出现一长串 UUID；写入 ID 的旧数据仍然兼容。
func (s *Service) Find(ctx context.Context, idOrName string) (ServiceRow, error) {
	key := strings.TrimSpace(idOrName)
	if key == "" {
		return ServiceRow{}, apperr.Validation("需要 serviceId（服务名或 ID）", nil)
	}
	row, err := s.findOptional(ctx, key)
	if err != nil {
		return ServiceRow{}, err
	}
	if row == nil {
		return ServiceRow{}, apperr.NotFound("服务 " + key)
	}
	return *row, nil
}

// findOptional 按 ID、key、名称依次查找，找不到返回 (nil, nil)。
func (s *Service) findOptional(ctx context.Context, idOrName string) (*ServiceRow, error) {
	key := strings.TrimSpace(idOrName)
	if key == "" {
		return nil, nil
	}
	if row, err := s.repo.FindByID(ctx, key); err != nil || row != nil {
		return row, err
	}
	if row, err := s.repo.FindByKey(ctx, key); err != nil || row != nil {
		return row, err
	}
	rows, err := s.repo.List(ctx)
	if err != nil {
		return nil, err
	}
	for i := range rows {
		if strings.EqualFold(strings.TrimSpace(rows[i].Name), key) {
			return &rows[i], nil
		}
	}
	return nil, nil
}

// FindTarget 返回环境目标，不存在时返回业务错误（提示里带上环境名，便于定位）。
func (s *Service) FindTarget(ctx context.Context, serviceID, env string) (TargetRow, error) {
	row, err := s.repo.FindTarget(ctx, serviceID, env)
	if err != nil {
		return TargetRow{}, err
	}
	if row == nil {
		return TargetRow{}, apperr.NotFound(env + " 环境的发布目标")
	}
	return *row, nil
}

// MetaInput 是可更新的服务基本属性。制品类型限定 image / jar / war。
type MetaInput struct {
	Runtime      string `json:"runtime"`
	DeployMode   string `json:"deployMode"`
	ArtifactType string `json:"artifactType"`
	HealthURL    string `json:"healthCheckUrl"`
}

// UpdateMeta 更新服务的基本属性并返回最新视图。
func (s *Service) UpdateMeta(ctx context.Context, id string, in MetaInput) (ServiceView, error) {
	if _, err := s.MustFind(ctx, id); err != nil {
		return ServiceView{}, err
	}
	runtime := strings.TrimSpace(in.Runtime)
	deployMode := strings.TrimSpace(in.DeployMode)
	artifactType := strings.TrimSpace(in.ArtifactType)
	healthURL := strings.TrimSpace(in.HealthURL)
	if artifactType == "" {
		artifactType = "image"
	}
	switch artifactType {
	case "image", "jar", "war":
	default:
		return ServiceView{}, apperr.Validation("制品类型只能是 image / jar / war", nil)
	}
	if err := s.repo.UpdateMeta(ctx, id, runtime, deployMode, artifactType, healthURL); err != nil {
		return ServiceView{}, err
	}
	return s.Detail(ctx, id)
}

func toView(row ServiceRow) ServiceView {
	return ServiceView{
		ID:             row.ID,
		Key:            row.Key,
		Name:           row.Name,
		Owner:          row.Owner,
		RepoURL:        row.RepoURL,
		DefaultBranch:  row.DefaultBranch,
		JenkinsJob:     row.JenkinsJob,
		Runtime:        row.Runtime,
		DeployMode:     row.DeployMode,
		ArtifactType:   row.ArtifactType,
		HealthCheckURL: row.HealthCheckURL,
		DockerfilePath: row.DockerfilePath,
		BuildArgs:      row.BuildArgs,
		HasGitCred:     row.GitCredential != "",
		BuildImage:     row.BuildImage,
		BuildCommands:  row.BuildCommands,
		BuildBaseImage: row.BuildBaseImage,
	}
}

// BuildConfigInput 是平台内构建配置的更新入参。
// 字符串字段为 nil 表示「不修改」，因此发布弹窗只改代码地址时不会清掉
// 服务页里已经配好的 Dockerfile 路径 / 构建参数。
type BuildConfigInput struct {
	RepoURL        *string `json:"repoUrl"`
	DefaultBranch  *string `json:"defaultBranch"`
	DockerfilePath *string `json:"dockerfilePath"`
	BuildArgs      *string `json:"buildArgs"`
	// GitCredential 为 nil 表示不修改；传入 "*" 表示清空。
	GitCredential *string `json:"gitCredential"`
	// Language 是服务使用的语言（取值来自「构建工具链」页面）。
	// 它决定发布时用哪套通用 Jenkinsfile：编译容器、编译命令、产物位置都随语言变。
	// 落库复用 services.runtime 列——同一个概念不新增第二列。
	Language *string `json:"language"`
	// 以下是构建工具链的服务级覆盖：nil 表示不修改，空串表示清空（回到工具链默认值）。
	// 同一个语言在不同项目里版本可能不一样（Java 8 / Java 17），所以粒度到服务。
	BuildImage     *string `json:"buildImage"`
	BuildCommands  *string `json:"buildCommands"`
	BuildBaseImage *string `json:"buildBaseImage"`
}

// UpdateBuildConfig 更新服务的平台内构建配置并返回最新视图。
// git 凭据在落库前用 cipher 加密，读取时只回传「是否已配置」标志。
func (s *Service) UpdateBuildConfig(ctx context.Context, id string, in BuildConfigInput) (ServiceView, error) {
	existing, err := s.MustFind(ctx, id)
	if err != nil {
		return ServiceView{}, err
	}

	repoURL := existing.RepoURL
	if in.RepoURL != nil {
		repoURL = strings.TrimSpace(*in.RepoURL)
		if err := validateRepoURL(repoURL); err != nil {
			return ServiceView{}, err
		}
	}
	defaultBranch := existing.DefaultBranch
	if defaultBranch == "" {
		defaultBranch = "master"
	}
	if in.DefaultBranch != nil {
		defaultBranch = strings.TrimSpace(*in.DefaultBranch)
		if defaultBranch == "" {
			defaultBranch = "master"
		}
	}
	dockerfilePath := existing.DockerfilePath
	if in.DockerfilePath != nil {
		dockerfilePath = strings.TrimSpace(*in.DockerfilePath)
	}
	buildArgs := existing.BuildArgs
	if in.BuildArgs != nil {
		buildArgs = strings.TrimSpace(*in.BuildArgs)
	}

	encrypted := existing.GitCredential
	if in.GitCredential != nil {
		cred := strings.TrimSpace(*in.GitCredential)
		switch {
		case cred == "*":
			encrypted = "" // 清空
		case cred != "":
			if s.cipher == nil {
				return ServiceView{}, apperr.Internal("未配置凭据加密密钥", nil)
			}
			enc, err := s.cipher.Encrypt(cred)
			if err != nil {
				return ServiceView{}, apperr.Internal("加密 git 凭据失败", err)
			}
			encrypted = enc
		}
	}

	// 语言（runtime 列）：决定发布时用哪套通用流水线模板。
	// 只在调用方显式传了才改；传空字符串等于保持原值，避免「只改仓库地址」
	// 那次 PATCH 把语言顺手清掉。
	language := strings.TrimSpace(existing.Runtime)
	if in.Language != nil {
		raw := strings.TrimSpace(*in.Language)
		if raw == "" {
			raw = "java"
		}
		if !s.validLanguage(raw) {
			return ServiceView{}, apperr.Validation("语言只能是「构建工具链」页面里已启用的语言", nil)
		}
		language = raw
	}

	// 工具链覆盖项：nil 不改；空串清空，回到「构建工具链」页面的默认值。
	buildImage := existing.BuildImage
	if in.BuildImage != nil {
		buildImage = strings.TrimSpace(*in.BuildImage)
	}
	buildCommands := existing.BuildCommands
	if in.BuildCommands != nil {
		buildCommands = strings.TrimSpace(*in.BuildCommands)
	}
	buildBaseImage := existing.BuildBaseImage
	if in.BuildBaseImage != nil {
		buildBaseImage = strings.TrimSpace(*in.BuildBaseImage)
	}

	if err := s.repo.UpdateBuildConfig(ctx, id, repoURL, defaultBranch, dockerfilePath, buildArgs, encrypted, language,
		buildImage, buildCommands, buildBaseImage); err != nil {
		return ServiceView{}, err
	}
	return s.Detail(ctx, id)
}

// validLanguage 校验语言取值。
//
// 可用语言由「构建工具链」页面维护，组装根会把 releases.ValidLanguage 注入进来；
// 未注入时（单测等场景）退回内置清单，避免因为缺少外部模块而拒绝所有取值。
func (s *Service) validLanguage(raw string) bool {
	if s.languageValidator != nil {
		return s.languageValidator(raw)
	}
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "java", "maven", "spring", "springboot", "jdk",
		"node", "nodejs", "npm", "vue", "react", "frontend", "web",
		"python", "py", "django", "flask", "fastapi",
		"go", "golang", "other", "make", "makefile":
		return true
	}
	return false
}

// validateRepoURL 只做最低限度的格式校验：空串表示「不自动构建」，
// 非空时必须是 http(s) / ssh / git 协议地址，避免把任意文本当仓库地址传给 Kaniko。
func validateRepoURL(raw string) error {
	if err := gitaccess.ValidateURL(raw); err != nil {
		return apperr.Validation(err.Error(), nil)
	}
	if raw == "" {
		return nil
	}
	for _, prefix := range []string{"https://", "http://", "ssh://", "git://", "git@"} {
		if strings.HasPrefix(raw, prefix) {
			if len(raw) > 512 {
				return apperr.Validation("代码地址不能超过 512 个字符", nil)
			}
			return nil
		}
	}
	return apperr.Validation("代码地址需以 http(s)://、ssh://、git:// 或 git@ 开头", nil)
}

// JenkinsBound 判断服务是否绑定了 Jenkins 集成。
//
// 用于渲染发布脚本：绑了 Jenkins 的服务由 Jenkins 执行（给出 Jenkinsfile），
// 没绑的由平台内构建执行（给出平台自己的脚本）。查不到一律按「未绑定」处理，
// 让调用方回落到平台内构建，不至于因为一次查询失败就渲染出错误的流水线。
func (s *Service) JenkinsBound(ctx context.Context, id string) bool {
	if strings.TrimSpace(id) == "" {
		return false
	}
	b, err := s.repo.ReadBindings(ctx, id)
	if err != nil {
		return false
	}
	return strings.TrimSpace(b.JenkinsIntegrationID) != ""
}

// GitCredential 返回服务配置的 git 访问凭据明文（供构建引擎 clone 私有仓库）。
// 仅供内部构建链路调用，绝不通过 HTTP 暴露。
func (s *Service) GitCredential(ctx context.Context, id string) (string, error) {
	row, err := s.MustFind(ctx, id)
	if err != nil {
		return "", err
	}
	if row.GitCredential == "" {
		return "", nil
	}
	if s.cipher == nil {
		return "", apperr.Internal("未配置凭据加密密钥", nil)
	}
	return s.cipher.Decrypt(row.GitCredential)
}
