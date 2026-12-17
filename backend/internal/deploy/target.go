// Package deploy 描述「一次发布要发到哪里、怎么发」。
//
// 发布编排（releases）只认识本包定义的 Target / Request / Deployer，
// 不认识 K8s REST 也不认识 SSH；两种目标的具体动作分别在 k8s.go 与 vm.go 里。
// 加第三种目标（例如 Serverless）时，只需要再实现一个 Deployer 并注册，
// 不必改状态机、SSE、审批与前端流水线协议。
package deploy

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	TypeK8s = "k8s"
	TypeVM  = "vm"
)

// 虚拟机交付制品的三种方式。空串按 image 解释，保证历史数据可读。
const (
	ArtifactImage = "image"
	ArtifactJar   = "jar"
	ArtifactWar   = "war"
)

// Target 是发布目标的全部配置。凭据不在这里：只存集群 ID / 主机 ID，
// 真正连接时按 ID 从加密列读取，避免明文口令随发布单扩散到日志和 SSE。
type Target struct {
	Type string `json:"type"`

	// K8s 目标
	ClusterID  string `json:"clusterId,omitempty"`
	Namespace  string `json:"namespace,omitempty"`
	Deployment string `json:"deployment,omitempty"`
	Container  string `json:"container,omitempty"`
	ImageRepo  string `json:"imageRepo,omitempty"`
	// WorkloadKind 是工作负载类型：Deployment / StatefulSet。空串按 Deployment 解释，
	// 保证历史 target_json 可直接读取。
	WorkloadKind string `json:"workloadKind,omitempty"`
	// Manifest 只在「首次发布、目标工作负载还不存在」时使用：
	// 用户可以在发布表单里编辑 Deployment / StatefulSet 的 YAML，平台按它创建。
	// 后续发布只改镜像，不再回放这份初始 YAML。
	Manifest string `json:"manifest,omitempty"`
	// RegistryID 指向「镜像仓库管理」里的连接配置，只存引用不存凭据。
	// 跳过构建时用它核对 tag；为空表示未绑定，执行器只提示不校验。
	RegistryID string `json:"registryId,omitempty"`

	// 虚拟机目标
	HostIDs      []string `json:"hostIds,omitempty"`
	AnsibleGroup string   `json:"ansibleGroup,omitempty"`
	DeployCmd    string   `json:"deployCmd,omitempty"`
	RestartCmd   string   `json:"restartCmd,omitempty"`
	HealthURL    string   `json:"healthUrl,omitempty"`
	// ArtifactType 描述虚拟机如何交付制品：image / jar / war，空串按 image。
	// jar / war 表示不是镜像部署，而是下发 Java 包（如 app-1.4.2.jar）。
	ArtifactType string `json:"artifactType,omitempty"`
	// Artifact 是 jar / war 部署时的制品下载地址（URL）或制品文件名。
	Artifact string `json:"artifact,omitempty"`
}

// K8s 工作负载类型。平台上只支持这两种；空串等价于 Deployment。
const (
	WorkloadDeployment  = "Deployment"
	WorkloadStatefulSet = "StatefulSet"
)

// Validate 只做「配置是否自洽」的校验，不检查目标是否可达。
// 可达性在部署器真实执行时验证，错误会带出具体目标与原因。
func (t Target) Validate() error {
	switch t.Type {
	case TypeK8s:
		missing := []string{}
		if strings.TrimSpace(t.ClusterID) == "" {
			missing = append(missing, "集群")
		}
		if strings.TrimSpace(t.Namespace) == "" {
			missing = append(missing, "命名空间")
		}
		if strings.TrimSpace(t.Deployment) == "" {
			missing = append(missing, "Deployment")
		}
		if len(missing) > 0 {
			return fmt.Errorf("K8s 目标缺少%s，请在发布表单里补全", strings.Join(missing, " / "))
		}
		if strings.TrimSpace(t.Manifest) != "" {
			if _, _, _, err := ParseWorkloadManifest(t.Manifest); err != nil {
				return err
			}
		}
		if kind := normalizeWorkloadKind(t.WorkloadKind); kind == "" {
			return fmt.Errorf("未知的工作负载类型 %q（只能是 Deployment / StatefulSet）", t.WorkloadKind)
		}
	case TypeVM:
		if len(t.HostIDs) > 20 {
			return fmt.Errorf("一次发布最多选择 20 台主机")
		}
		switch t.ArtifactType {
		case "", ArtifactImage, ArtifactJar, ArtifactWar:
		default:
			return fmt.Errorf("未知的制品类型 %q（只能是 image / jar / war）", t.ArtifactType)
		}
	default:
		return fmt.Errorf("未知的部署目标类型 %q（只能是 k8s / vm）", t.Type)
	}
	if len(t.DeployCmd) > 4000 || len(t.RestartCmd) > 4000 {
		return fmt.Errorf("部署命令不能超过 4000 字符")
	}
	if strings.ContainsAny(t.DeployCmd+t.RestartCmd, "\x00") {
		return fmt.Errorf("部署命令不能包含空字节")
	}
	return nil
}

// NormalizeManifest 读取首次发布 YAML 里的 kind / name / namespace，
// 补齐 Target 的工作负载类型与坐标。YAML 本身仍是配置的唯一来源。
func (t *Target) NormalizeManifest() error {
	if t.Type != TypeK8s || strings.TrimSpace(t.Manifest) == "" {
		return nil
	}
	kind, name, namespace, err := ParseWorkloadManifest(t.Manifest)
	if err != nil {
		return err
	}
	// YAML 是首次发布的配置主体：用户可能在编辑器里改了 name / namespace，
	// 以 YAML 为准，避免表单坐标和实际创建出来的工作负载对不上。
	t.WorkloadKind = kind
	t.Deployment = name
	if strings.TrimSpace(namespace) != "" {
		t.Namespace = namespace
	} else if strings.TrimSpace(t.Namespace) == "" {
		t.Namespace = "default"
	}
	return nil
}

// ParseWorkloadManifest 只解析工作负载 YAML 的身份字段，并校验类型。
// 更细的字段交给 K8s API 校验，避免平台重复实现一遍 schema。
func ParseWorkloadManifest(manifest string) (kind, name, namespace string, err error) {
	var doc struct {
		Kind     string `yaml:"kind"`
		Metadata struct {
			Name      string `yaml:"name"`
			Namespace string `yaml:"namespace"`
		} `yaml:"metadata"`
	}
	if err := yaml.Unmarshal([]byte(manifest), &doc); err != nil {
		return "", "", "", fmt.Errorf("工作负载 YAML 解析失败：%w", err)
	}
	kind = normalizeWorkloadKind(doc.Kind)
	if kind == "" {
		return "", "", "", fmt.Errorf("YAML kind 只能是 Deployment / StatefulSet，当前为 %q", doc.Kind)
	}
	name = strings.TrimSpace(doc.Metadata.Name)
	if name == "" {
		return "", "", "", fmt.Errorf("YAML 中缺少 metadata.name")
	}
	return kind, name, strings.TrimSpace(doc.Metadata.Namespace), nil
}

func normalizeWorkloadKind(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "", "deployment":
		return WorkloadDeployment
	case "statefulset":
		return WorkloadStatefulSet
	default:
		return ""
	}
}

// WorkloadKindOrDefault 返回可直接用于 API 路径的工作负载类型。
func (t Target) WorkloadKindOrDefault() string {
	if kind := normalizeWorkloadKind(t.WorkloadKind); kind != "" {
		return kind
	}
	return WorkloadDeployment
}

// Merge 用 override 覆盖 base 的目标配置，语义是「只改传过来的字段」。
//
// 前端「立即发布」只让人改命名空间 + 服务名称，其余（集群、镜像地址、
// 部署命令）仍然沿用模板，因此这里按字段合并而不是整体替换。
// 目标类型一旦不同，另一类型的坐标必须整体丢弃：否则会把虚拟机的
// 主机 ID 带进 K8s 目标里，执行时看到一串不相干的字段。
func Merge(base, override Target) Target {
	if override.Type != "" && override.Type != base.Type {
		merged := override
		if merged.Type == TypeK8s {
			merged.HostIDs, merged.AnsibleGroup = nil, ""
			merged.DeployCmd, merged.RestartCmd, merged.HealthURL = "", "", ""
			merged.ArtifactType, merged.Artifact = "", ""
		} else {
			merged.ClusterID, merged.Namespace, merged.Deployment = "", "", ""
			merged.Container = ""
		}
		if merged.ImageRepo == "" {
			merged.ImageRepo = base.ImageRepo
		}
		if merged.RegistryID == "" {
			merged.RegistryID = base.RegistryID
		}
		return merged
	}

	merged := base
	merged.HostIDs = append([]string{}, base.HostIDs...)
	if override.Type != "" {
		merged.Type = override.Type
	}
	if override.ClusterID != "" {
		merged.ClusterID = override.ClusterID
	}
	if override.Namespace != "" {
		merged.Namespace = override.Namespace
	}
	if override.Deployment != "" {
		merged.Deployment = override.Deployment
	}
	if override.Container != "" {
		merged.Container = override.Container
	}
	if override.WorkloadKind != "" {
		merged.WorkloadKind = override.WorkloadKind
	}
	if override.Manifest != "" {
		merged.Manifest = override.Manifest
	}
	if override.ImageRepo != "" {
		merged.ImageRepo = override.ImageRepo
	}
	if override.RegistryID != "" {
		merged.RegistryID = override.RegistryID
	}
	if len(override.HostIDs) > 0 {
		merged.HostIDs = append([]string{}, override.HostIDs...)
	}
	if override.AnsibleGroup != "" {
		merged.AnsibleGroup = override.AnsibleGroup
	}
	if override.DeployCmd != "" {
		merged.DeployCmd = override.DeployCmd
	}
	if override.RestartCmd != "" {
		merged.RestartCmd = override.RestartCmd
	}
	if override.HealthURL != "" {
		merged.HealthURL = override.HealthURL
	}
	if override.ArtifactType != "" {
		merged.ArtifactType = override.ArtifactType
	}
	if override.Artifact != "" {
		merged.Artifact = override.Artifact
	}
	return merged
}

// ParseTarget 兼容历史发布单：空 JSON 一律视为「虚拟机 / 预演」。
func ParseTarget(raw string) (Target, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "{}" {
		return Target{Type: TypeVM}, nil
	}
	var t Target
	if err := json.Unmarshal([]byte(raw), &t); err != nil {
		return Target{}, fmt.Errorf("发布目标配置不是合法 JSON: %w", err)
	}
	if t.Type == "" {
		t.Type = TypeVM
	}
	return t, nil
}

func (t Target) JSON() string {
	raw, err := json.Marshal(t)
	if err != nil {
		return "{}"
	}
	return string(raw)
}

// Image 拼出本次要部署的完整镜像地址。K8s 未填仓库时用平台默认制品库，
// 虚拟机命令里也会以 {{image}} 占位符注入同一个值，保证两种目标版本一致。
func (t Target) Image(serviceKey, version string) string {
	repo := strings.TrimSpace(t.ImageRepo)
	if repo == "" {
		repo = "harbor.pcxx.internal/" + serviceKey
	}
	return strings.TrimSuffix(repo, "/") + ":" + version
}

// Render 展开命令模板。只替换固定的几个占位符，不做 shell 字符串拼接之外的事，
// 命令内容本身由管理员填写，日志里会原样打印出来供审计。
func (t Target) Render(cmd string, req Request) string {
	return strings.NewReplacer(
		"{{image}}", req.Image,
		"{{artifact}}", t.Artifact,
		"{{service}}", req.ServiceKey,
		"{{version}}", req.Version,
		"{{env}}", req.Env,
		"{{port}}", fmt.Sprintf("%d", req.Port),
	).Replace(cmd)
}

// Summary 是给列表和审计用的一句话目标描述。
func (t Target) Summary() string {
	if t.Type == TypeK8s {
		return fmt.Sprintf("K8s %s %s/%s/%s", t.WorkloadKindOrDefault(), t.ClusterID, t.Namespace, t.Deployment)
	}
	if len(t.HostIDs) > 0 {
		return fmt.Sprintf("虚拟机 %d 台", len(t.HostIDs))
	}
	if t.AnsibleGroup != "" {
		return "虚拟机主机组 " + t.AnsibleGroup
	}
	return "虚拟机（未指定主机）"
}

// SplitImageReference 把 host:5000/proj/app:v1.2.3 拆成 (host:5000/proj/app, v1.2.3)。
//
// 只有「最后一个冒号位于最后一个斜杠之后」才算 tag 分隔符：
// 否则 registry 的端口号（host:5000/app）会被误当成 tag。
func SplitImageReference(ref string) (repo, tag string) {
	ref, _, _ = strings.Cut(strings.TrimSpace(ref), "@")
	if ref == "" {
		return "", ""
	}
	slash := strings.LastIndex(ref, "/")
	if idx := strings.LastIndex(ref, ":"); idx > slash {
		return ref[:idx], ref[idx+1:]
	}
	return ref, ""
}

// ValidateImageReference 校验镜像地址形态，不做任何网络请求。
// 允许 registry 端口、多级路径与 tag，但拒绝空白、协议前缀与过长的值，
// 避免把一段任意文本拼进 K8s 镜像字段或 shell 命令。
func ValidateImageReference(ref string) error {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return fmt.Errorf("镜像地址不能为空")
	}
	if len(ref) > 512 {
		return fmt.Errorf("镜像地址不能超过 512 字符")
	}
	if strings.ContainsAny(ref, " \t\r\n\x00") {
		return fmt.Errorf("镜像地址不能包含空白字符")
	}
	if strings.Contains(ref, "://") {
		return fmt.Errorf("镜像地址不要带协议前缀（应为 registry/项目/镜像:tag）")
	}
	repo, tag := SplitImageReference(ref)
	if repo == "" || strings.HasPrefix(ref, ":") {
		return fmt.Errorf("镜像地址不合法：%s", ref)
	}
	if tag != "" && len(tag) > 128 {
		return fmt.Errorf("镜像 tag 不能超过 128 字符")
	}
	return nil
}

// Request 是执行一个部署阶段所需的全部上下文。
type Request struct {
	Target      Target
	ServiceKey  string
	ServiceName string
	Version     string
	Env         string
	Image       string
	Port        int
	HealthURL   string
	DryRun      bool
	Timeout     time.Duration
	// GrayWeights 是灰度放量序列（百分比，如 [10,50,100]）。
	// 空表示一次性全量，不灰度。虚拟机部署按此序列分批重启主机。
	GrayWeights []int
}

// Deployer 是目标能力的统一抽象，对应流水线的第 3~5 步。
// Apply = 把新版本写到目标上；Rollout = 让新版本接管流量；Verify = 确认可用。
// log 用于把实时输出推给 SSE，实现必须逐行调用而不是最后一次性返回。
type Deployer interface {
	Type() string
	Apply(ctx context.Context, req Request, log func(string)) error
	Rollout(ctx context.Context, req Request, log func(string)) error
	Verify(ctx context.Context, req Request, log func(string)) error
}

// Registry 按目标类型索引部署器，由组装根注入 Runner。
type Registry map[string]Deployer

func (r Registry) For(targetType string) (Deployer, error) {
	d := r[targetType]
	if d == nil {
		return nil, fmt.Errorf("未注册部署目标类型 %q，无法执行发布", targetType)
	}
	return d, nil
}

const prefixDry = "[预演] "

func dryPrefix(req Request) string {
	if req.DryRun {
		return prefixDry
	}
	return "[真实执行] "
}
