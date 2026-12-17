package kubernetes

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/pcxx/ops-platform/internal/gitaccess"
	"github.com/pcxx/ops-platform/internal/modules/k8s"
)

type Runner struct {
	ClientForJob    func(context.Context) (*k8s.Client, error)
	Client          *k8s.Client
	Namespace       string
	ImagePullSecret string
	GitImage        string
	Profile         PodProfile
}

// StepSpec 描述一次 Kubernetes Runner Job 的完整运行参数。
type StepSpec struct {
	Image    string
	Command  []string
	Args     []string
	Env      map[string]string
	WorkDir  string
	RepoURL  string
	Branch   string
	GitCred  string
	GitImage string
}

// Run 以无参方式运行单个容器镜像（保持历史接口兼容）。
func (r Runner) Run(ctx context.Context, image string, log func(string)) (string, error) {
	return r.RunSpec(ctx, StepSpec{Image: image}, log)
}

// RunSpec 创建独立 Kubernetes Job 运行步骤：支持自定义命令/参数/环境变量，
// 以及可选的 Git 源码检出 initContainer（私有仓库凭据通过临时 Secret 注入并在结束后清理）。
func (r Runner) RunSpec(ctx context.Context, step StepSpec, log func(string)) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if strings.TrimSpace(step.Image) == "" {
		return "", fmt.Errorf("未指定任务运行镜像")
	}

	if r.ClientForJob != nil {
		c, err := r.ClientForJob(ctx)
		if err != nil {
			return "", err
		}
		r.Client = c
	}
	if r.Client == nil {
		return "", fmt.Errorf("未配置 Runner 客户端")
	}
	name := "pipeline-" + uuid.NewString()
	zero := 0
	disabled := false

	container := map[string]any{
		"name":            "step",
		"image":           step.Image,
		"securityContext": map[string]any{"allowPrivilegeEscalation": false, "runAsNonRoot": true, "runAsUser": 1000, "runAsGroup": 1000, "capabilities": map[string]any{"drop": []string{"ALL"}}},
		"resources":       r.Profile.resources(),
	}
	if len(step.Command) > 0 {
		container["command"] = step.Command
	}
	if len(step.Args) > 0 {
		container["args"] = step.Args
	}
	var initContainers, volumes, mounts []map[string]any
	var gitSecretName string
	envName := name + "-env"
	envList := []map[string]any{}
	if _, ok := step.Env["HOME"]; !ok {
		envList = append(envList, map[string]any{"name": "HOME", "value": "/tmp"})
	}
	if len(step.Env) > 0 {
		keys := make([]string, 0, len(step.Env))
		for k := range step.Env {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if k == "KUBE_CONFIG" || k == "config.json" {
				continue
			}
			envList = append(envList, map[string]any{"name": k, "valueFrom": map[string]any{"secretKeyRef": map[string]string{"name": envName, "key": k}}})
		}
		volumes = append(volumes, map[string]any{"name": "tool-env", "secret": map[string]any{"secretName": envName, "defaultMode": 288}})
		mounts = append(mounts, map[string]any{"name": "tool-env", "mountPath": "/run/pipeline-env", "readOnly": true})
	}
	container["env"] = envList
	if repoURL := strings.TrimSpace(step.RepoURL); repoURL != "" {
		volumes = append(volumes, map[string]any{"name": "workspace", "emptyDir": map[string]any{}})
		mounts = append(mounts, map[string]any{"name": "workspace", "mountPath": "/workspace"})
		workDir := strings.TrimSpace(step.WorkDir)
		if workDir == "" {
			workDir = "/workspace"
		}
		container["workingDir"] = workDir

		gitImage := strings.TrimSpace(step.GitImage)
		if gitImage == "" {
			gitImage = strings.TrimSpace(r.GitImage)
		}
		if gitImage == "" {
			gitImage = "alpine/git:latest"
		}
		branch := strings.TrimSpace(step.Branch)
		if branch == "" {
			branch = "master"
		}

		cloneMounts := []map[string]any{{"name": "workspace", "mountPath": "/workspace"}}
		cloneEnv := []map[string]any{{"name": "GIT_TERMINAL_PROMPT", "value": "0"}}
		cloneScript := fmt.Sprintf("git clone --depth 1 --branch %s -- %s /workspace", shQuote(branch), shQuote(repoURL))
		if strings.TrimSpace(step.GitCred) != "" {
			if err := gitaccess.ValidateURL(repoURL); err != nil {
				return "", err
			}
			gitSecretName = name + "-git"
			volumes = append(volumes, map[string]any{
				"name":   "git-auth",
				"secret": map[string]any{"secretName": gitSecretName, "defaultMode": 360},
			})
			cloneMounts = append(cloneMounts, map[string]any{"name": "git-auth", "mountPath": "/git-auth", "readOnly": true})
			cloneEnv = append(cloneEnv,
				map[string]any{"name": "GIT_ASKPASS", "value": "/git-auth/askpass"},
				map[string]any{"name": "GIT_AUTH_DIR", "value": "/git-auth"},
			)
		}

		initContainers = append(initContainers, map[string]any{
			"name": "git-clone", "securityContext": container["securityContext"], "imagePullPolicy": "IfNotPresent",
			"image":        gitImage,
			"command":      []string{"/bin/sh", "-c", cloneScript},
			"env":          cloneEnv,
			"volumeMounts": cloneMounts,
			"resources":    r.Profile.resources(),
		})
	} else if workDir := strings.TrimSpace(step.WorkDir); workDir != "" {
		container["workingDir"] = workDir
	}

	if len(mounts) > 0 {
		container["volumeMounts"] = mounts
	}
	spec := k8s.JobSpec{
		Name: name, Namespace: r.Namespace, BackoffLimit: &zero, ActiveDeadlineSeconds: activeDeadlineSeconds(ctx), TTLSecondsAfterFinished: 300,
		AutomountServiceAccountToken: &disabled, FSGroup: 1000,
		NodeSelector: r.Profile.NodeSelector, Tolerations: r.Profile.Tolerations,
		Labels:         map[string]string{"app.kubernetes.io/managed-by": "ops-platform"},
		InitContainers: initContainers,
		Containers:     []map[string]any{container},
		Volumes:        volumes,
	}
	if r.ImagePullSecret != "" {
		spec.ImagePullSecrets = []string{r.ImagePullSecret}
	}

	uid, err := r.Client.CreateJob(ctx, spec)
	if err != nil {
		return name, fmt.Errorf("创建 Job %s/%s: %w", r.Namespace, name, err)
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := r.Client.DeleteJobInstance(cleanup, r.Namespace, name, uid); err != nil {
			slog.Warn("清理流水线 Job 失败", "namespace", r.Namespace, "job", name, "error", err)
			log(fmt.Sprintf("清理 Job %s/%s 失败：%v", r.Namespace, name, err))
		}
	}()
	if len(step.Env) > 0 {
		if err := r.Client.CreateSecret(ctx, r.Namespace, envName, name, uid, step.Env); err != nil {
			return name, fmt.Errorf("创建任务环境 Secret 失败: %w", err)
		}
		defer func() {
			cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if e := r.Client.DeleteSecret(cleanup, r.Namespace, envName); e != nil {
				log("任务环境由 Job 垃圾回收接管")
			}
		}()
	}
	if gitSecretName != "" {
		if err := r.Client.CreateSecret(ctx, r.Namespace, gitSecretName, name, uid, gitaccess.Files(step.GitCred)); err != nil {
			return name, fmt.Errorf("创建临时 Git Secret 失败: %w", err)
		}
		defer func() {
			cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if e := r.Client.DeleteSecret(cleanup, r.Namespace, gitSecretName); e != nil {
				log("凭据清理由 Job 垃圾回收接管")
			}
		}()
	}
	log("Kubernetes Job " + name)
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	logged := false
	for {
		status, err := r.Client.JobStatus(ctx, r.Namespace, name)
		if ctx.Err() != nil {
			return name, ctx.Err()
		}
		if err != nil {
			return name, err
		}
		finished := status.Complete
		if !logged {
			pods, err := r.Client.JobPods(ctx, r.Namespace, name)
			if err != nil {
				return name, err
			}
			if len(pods) > 0 {
				err = r.Client.StreamJobLogs(ctx, r.Namespace, pods[0], "step", log)
				if ctx.Err() != nil {
					return name, ctx.Err()
				}
				if err != nil && finished {
					log("读取任务日志失败：" + err.Error())
				}
				logged = err == nil
			}
		}
		if finished {
			if status.Succeeded == 0 {
				return name, fmt.Errorf("任务 %s 失败：%s", name, status.Reason)
			}
			return name, nil
		}

		select {
		case <-ctx.Done():
			return name, ctx.Err()
		case <-ticker.C:
		}
	}
}

func activeDeadlineSeconds(ctx context.Context) int64 {
	const maximum = 10 * time.Minute
	deadline, ok := ctx.Deadline()
	if !ok {
		return int64(maximum / time.Second)
	}
	remaining := min(maximum, time.Until(deadline))
	return max(1, int64((remaining+time.Second-1)/time.Second))
}

func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
