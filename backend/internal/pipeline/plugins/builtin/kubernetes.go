package builtin

import (
	"context"
	"fmt"
	"strings"

	"github.com/pcxx/ops-platform/internal/pipeline/plugins"
	kuberunner "github.com/pcxx/ops-platform/internal/pipeline/runner/kubernetes"
)

// ClusterRepoResolver 根据 serviceId 解析代码仓库地址、默认分支与 Git 凭据，
// 供 maven / npm / sonarqube / helm 等集群任务在运行前拉取源码。
type ClusterRepoResolver func(ctx context.Context, serviceRef string) (repoURL, defaultBranch, gitCred string, err error)

type clusterJob struct {
	runner      kuberunner.Runner
	name, image string
	resolveRepo ClusterRepoResolver
}

func RegisterClusterJobs(reg *plugins.Registry, runner kuberunner.Runner, imageFor func(string) string, resolveRepo ...ClusterRepoResolver) error {
	var resolver ClusterRepoResolver
	if len(resolveRepo) > 0 {
		resolver = resolveRepo[0]
	}
	for _, name := range []string{"maven", "gradle", "npm", "unit-test", "integration-test", "sonarqube", "buildkit", "kaniko", "helm", "ansible", "ssh", "email", "webhook"} {
		image := strings.TrimSpace(imageFor(name))
		if image == "" {
			continue
		}
		plugin := clusterJob{runner: runner, name: name, image: image, resolveRepo: resolver}
		if err := reg.Register(plugin); err != nil {
			return err
		}
		if err := reg.Describe(plugin.Name(), plugin.Version(), "运行 Kubernetes 任务（支持拉取代码、自定义命令与环境变量）", "CI/CD"); err != nil {
			return err
		}
	}
	return nil
}
func (p clusterJob) Name() string  { return p.name }
func (clusterJob) Version() string { return "v1" }
func (p clusterJob) Execute(ctx context.Context, input map[string]any) (map[string]any, error) {
	var logs []string
	out, err := p.ExecuteStream(ctx, input, func(line string) { logs = append(logs, line) })
	if err != nil {
		return nil, err
	}
	out[plugins.OutputLogs] = logs
	return out, nil
}

func (p clusterJob) ExecuteStream(ctx context.Context, input map[string]any, log func(string)) (map[string]any, error) {
	if p.runner.Client == nil && p.runner.ClientForJob == nil {
		return nil, fmt.Errorf("未配置构建集群")
	}
	str := func(key string) string { v, _ := input[key].(string); return strings.TrimSpace(v) }

	spec := kuberunner.StepSpec{
		Image:   p.image,
		WorkDir: str("workDir"),
	}
	if override := str("image"); override != "" {
		spec.Image = override
	}
	// 支持传 command 字符串（自动走 /bin/sh -c）或字符串数组。
	if rawCmd, ok := input["command"]; ok {
		switch c := rawCmd.(type) {
		case string:
			if t := strings.TrimSpace(c); t != "" {
				spec.Command = []string{"/bin/sh", "-c", t}
			}
		default:
			spec.Command = parseStringList(rawCmd)
		}
	}
	if rawArgs, ok := input["args"]; ok {
		spec.Args = parseStringList(rawArgs)
	}
	if rawEnv, ok := input["env"]; ok {
		envMap := map[string]string{}
		for _, kv := range parseEnvList(rawEnv) {
			if k, v, ok := strings.Cut(kv, "="); ok && strings.TrimSpace(k) != "" {
				envMap[strings.TrimSpace(k)] = v
			}
		}
		if len(envMap) > 0 {
			spec.Env = envMap
		}
	}

	// 可选：指定 serviceId 时自动拉取代码仓库到 /workspace。
	if serviceRef := str("serviceId"); serviceRef != "" {
		if p.resolveRepo == nil {
			return nil, fmt.Errorf("缺少服务仓库解析器")
		}
		repoURL, defaultBranch, gitCred, err := p.resolveRepo(ctx, serviceRef)
		if err != nil {
			return nil, fmt.Errorf("解析服务仓库失败：%w", err)
		}
		spec.RepoURL = repoURL
		spec.Branch = str("branch")
		if spec.Branch == "" {
			spec.Branch = defaultBranch
		}
		spec.GitCred = gitCred
	}

	if len(spec.Command) == 0 && len(spec.Args) == 0 {
		if err := configureTool(p.name, input, &spec); err != nil {
			return nil, err
		}
	}
	job, err := p.runner.RunSpec(ctx, spec, log)
	if err != nil {
		return nil, err
	}
	result := map[string]any{"job": job}
	if p.name == "buildkit" && str("destination") != "" && input["command"] == nil && input["args"] == nil {
		result["image"] = str("destination")
	}
	return result, nil
}
