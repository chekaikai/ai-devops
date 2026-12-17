package builtin

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/pcxx/ops-platform/internal/deploy"
	runner "github.com/pcxx/ops-platform/internal/pipeline/runner/kubernetes"
)

// Tool presets use argv, not a shell built from repository-controlled values.
// Explicit command/args remain available for existing custom images.
func configureTool(name string, in map[string]any, spec *runner.StepSpec) error {
	get := func(key string) string { v, _ := in[key].(string); return strings.TrimSpace(v) }
	valid := func(v string) bool {
		return v != "" && !strings.HasPrefix(v, "-") && !strings.ContainsAny(v, "\x00\r\n")
	}
	if spec.Env == nil {
		spec.Env = map[string]string{}
	}
	switch name {
	case "maven":
		spec.Command = []string{"mvn", "-B", "-ntp", "-Dmaven.repo.local=/tmp/m2", "clean", "package"}
	case "gradle":
		spec.Env["GRADLE_USER_HOME"] = "/tmp/gradle"
		spec.Command = []string{"gradle", "--no-daemon", "build"}
	case "npm":
		spec.Command = []string{"/bin/sh", "-ec", "npm ci && npm run build"}
	case "sonarqube":
		key, server := get("projectKey"), get("serverUrl")
		u, err := url.Parse(server)
		if !valid(key) || err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
			return fmt.Errorf("SonarQube 需要 projectKey 和 serverUrl")
		}
		spec.Env["SONAR_HOST_URL"] = server
		spec.Env["SONAR_USER_HOME"] = "/tmp/sonar"
		spec.Command = []string{"sonar-scanner", "-Dsonar.projectKey=" + key, "-Dsonar.qualitygate.wait=true"}
	case "helm":
		chart := get("chart")
		if !valid(chart) {
			return fmt.Errorf("Helm 需要 chart 路径")
		}
		switch get("action") {
		case "", "lint":
			spec.Command = []string{"helm", "lint", chart}
		case "template", "upgrade":
			release, ns := get("release"), get("namespace")
			if !valid(release) || !valid(ns) {
				return fmt.Errorf("Helm 需要 release 和 namespace")
			}
			spec.Command = []string{"helm", get("action"), release, chart, "--namespace", ns}
			if get("action") == "upgrade" {
				if spec.Env["KUBE_CONFIG"] == "" {
					return fmt.Errorf("Helm 发布需要通过密钥变量传入 env.KUBE_CONFIG")
				}
				spec.Command = append(spec.Command, "--install", "--atomic", "--wait", "--timeout", "5m", "--kubeconfig", "/run/pipeline-env/KUBE_CONFIG")
			}
		default:
			return fmt.Errorf("不支持的 Helm 操作")
		}
		if f := get("valuesFile"); f != "" {
			if !valid(f) {
				return fmt.Errorf("valuesFile 无效")
			}
			spec.Command = append(spec.Command, "--values", f)
		}
	case "buildkit":
		addr, dest := get("address"), get("destination")
		if !strings.HasPrefix(addr, "tcp://") || strings.ContainsAny(dest, ",\r\n") || deploy.ValidateImageReference(dest) != nil {
			return fmt.Errorf("BuildKit 需要远端 tcp:// 地址和目标镜像")
		}
		spec.Command = []string{"buildctl", "--addr", addr, "build", "--frontend", "dockerfile.v0", "--local", "context=.", "--local", "dockerfile=.", "--output", "type=image,name=" + dest + ",push=true"}
		if spec.Env["config.json"] != "" {
			spec.Env["DOCKER_CONFIG"] = "/run/pipeline-env"
		}
	case "unit-test", "integration-test":
		if spec.RepoURL != "" {
			spec.Command = []string{"mvn", "-B", "-ntp", "-Dmaven.repo.local=/tmp/m2", "test"}
			if name == "integration-test" {
				spec.Command[4] = "verify"
			}
		}
	}
	return nil
}
