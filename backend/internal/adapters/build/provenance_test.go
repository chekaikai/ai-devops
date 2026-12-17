package build

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pcxx/ops-platform/internal/modules/k8s"
	"github.com/pcxx/ops-platform/internal/ports"
)

func TestDockerRejectsMissingBranch(t *testing.T) {
	repo := t.TempDir()
	for _, args := range [][]string{{"init", "-b", "main"}, {"-c", "user.email=test@localhost", "-c", "user.name=test", "commit", "--allow-empty", "-m", "initial"}} {
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git: %s", out)
		}
	}
	builder := NewDockerBuilder(t.TempDir(), time.Minute)
	if _, err := builder.clone(context.Background(), ports.BuildSpec{RepoURL: repo, Branch: "missing"}, func(string) {}); err == nil {
		t.Fatal("missing branch accepted")
	}
}

func TestIsolatedBuildProvenance(t *testing.T) {
	spec := ports.BuildSpec{RepoURL: os.Getenv("PHASE1_TEST_GIT"), Destination: os.Getenv("PHASE1_TEST_IMAGE"), Branch: "main", ExpectedCommit: os.Getenv("PHASE1_TEST_COMMIT"), GitCred: os.Getenv("PHASE1_TEST_GIT_CREDENTIAL"), RegistryInsecure: true}
	if spec.RepoURL == "" || spec.Destination == "" {
		t.Skip("requires isolated Git and registry fixtures")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var engine ports.BuildEngine = NewDockerBuilder(t.TempDir(), time.Minute)
	if cfg := os.Getenv("PHASE1_TEST_KUBECONFIG"); cfg != "" {
		data, err := os.ReadFile(cfg)
		if err != nil {
			t.Fatal(err)
		}
		client, err := k8s.NewClientFromRaw(k8s.RawClusterConn{Kubeconfig: string(data)})
		if err != nil {
			t.Fatal(err)
		}
		spec.ClusterID = "isolated"
		engine = NewKaniko(func(context.Context, string) (*k8s.Client, string, error) { return client, "isolated", nil }, "gcr.io/kaniko-project/executor:latest", "alpine/git:latest", "default", 90*time.Second)
	}
	recorded := false
	spec.RecordBuild = func(commit, digest string) error {
		recorded = commit == spec.ExpectedCommit && digestPattern.MatchString(digest)
		t.Logf("image digest %s", digest)
		return nil
	}
	_, password, _ := strings.Cut(spec.GitCred, ":")
	err := engine.Run(ctx, spec, func(line string) {
		if password != "" && strings.Contains(line, password) {
			t.Error("credential in log")
			return
		}
		t.Log(line)
	})
	if err != nil || !recorded {
		t.Fatalf("recorded=%t err=%v", recorded, err)
	}
}

func TestGitCredentialOutsideCheckout(t *testing.T) {
	repo := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatal(string(out))
		}
	}
	git("init", "-b", "main")
	git("-c", "user.email=test@localhost", "-c", "user.name=test", "commit", "--allow-empty", "-m", "initial")
	dir, err := NewDockerBuilder(t.TempDir(), time.Minute).clone(context.Background(), ports.BuildSpec{RepoURL: repo, Branch: "main", GitCred: "ci:fixture-secret"}, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, ".git", "config"))
	if err != nil || strings.Contains(string(data), "fixture-secret") {
		t.Fatal("invalid checkout credential handling")
	}
}

// 分支和提交都要「按记录检出」：分支存在但 HEAD 已经往前走了，
// 说明提单时记录的提交与本次实际构建的代码不是同一份，必须拒绝构建。
func TestDockerRejectsCommitMismatch(t *testing.T) {
	repo := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-b", "main")
	git("-c", "user.email=test@localhost", "-c", "user.name=test", "commit", "--allow-empty", "-m", "first")
	first := git("rev-parse", "HEAD")
	git("-c", "user.email=test@localhost", "-c", "user.name=test", "commit", "--allow-empty", "-m", "second")

	builder := NewDockerBuilder(t.TempDir(), time.Minute)
	err := builder.Run(context.Background(), ports.BuildSpec{
		RepoURL: repo, Branch: "main", Destination: "registry.local/test/app:1.0.0",
		ExpectedCommit: first,
	}, func(string) {})
	if err == nil || !strings.Contains(err.Error(), "提交已变化") {
		t.Fatalf("commit mismatch not rejected: %v", err)
	}
}

// Kaniko 的 clone 脚本必须同时钉住分支与提交，且凭据只来自挂载文件。
func TestKanikoCloneCommandPinsBranchAndCommit(t *testing.T) {
	cmd := (&Kaniko{}).cloneCommand(ports.BuildSpec{
		RepoURL: "https://example.com/team/app.git", Branch: "release/1.0",
		ExpectedCommit: "abc123", GitCred: "ci:fixture-secret",
	})
	for _, want := range []string{
		// emptyDir 属主是 root，clone 镜像可能以非 root 运行，必须显式信任工作区。
		"-c safe.directory=/workspace clone",
		"--branch 'release/1.0'",
		"refs/heads/release/1.0",
		`test "$sha" = 'abc123'`,
		"rev-parse HEAD",
	} {
		if !strings.Contains(cmd, want) {
			t.Fatalf("clone command missing %q: %s", want, cmd)
		}
	}
	if strings.Contains(cmd, "fixture-secret") {
		t.Fatalf("credential in clone command: %s", cmd)
	}
}
