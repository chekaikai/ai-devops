package catalog

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func initLocalRepo(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@localhost", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@localhost")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, ".ops-pipeline.yaml"), []byte("stages:\n  - name: s\n    steps:\n      - uses: echo\n"), 0644); err != nil {
		t.Fatal(err)
	}
	run("add", ".")
	run("commit", "-q", "-m", "add pipeline")
	return dir, run("rev-parse", "HEAD")
}

func TestReadGitFile(t *testing.T) {
	repo, head := initLocalRepo(t)
	content, commit, err := readGitFileUnchecked(context.Background(), repo, "", "main", ".ops-pipeline.yaml")
	if err != nil {
		t.Fatalf("readGitFile: %v", err)
	}
	if commit != head {
		t.Fatalf("commit = %q, want %q", commit, head)
	}
	if !strings.Contains(string(content), "uses: echo") {
		t.Fatalf("content = %q", content)
	}
}

func TestReadGitFileMissingAndTraversal(t *testing.T) {
	repo, _ := initLocalRepo(t)
	if _, _, err := readGitFileUnchecked(context.Background(), repo, "", "main", "../secret.txt"); err == nil {
		t.Fatal("expected traversal rejection")
	}
	if _, _, err := readGitFileUnchecked(context.Background(), repo, "", "main", "missing.yaml"); err == nil {
		t.Fatal("expected missing file error")
	} else if !strings.Contains(err.Error(), "不存在") {
		t.Fatalf("missing file error = %v", err)
	}
}
