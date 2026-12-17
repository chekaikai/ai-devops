package builtin

import (
	"context"
	"strings"
	"testing"

	"github.com/pcxx/ops-platform/internal/modules/connectivity"
	"github.com/pcxx/ops-platform/internal/notify"
)

func TestDeployDockerPluginSuccess(t *testing.T) {
	var ran []string
	p := deployDockerPlugin{
		resolveHost: func(_ context.Context, ref string) (string, string, connectivity.Credentials, error) {
			if ref != "docker-prod-01" {
				t.Fatalf("unexpected ref %q", ref)
			}
			return "docker-prod-01", "10.0.0.20", connectivity.Credentials{User: "root", Port: 22}, nil
		},
		resolveCred: func(_ context.Context, _, _ string) (DockerRegistryCred, error) {
			return DockerRegistryCred{Host: "192.168.2.102", Username: "admin", Password: "s'ecret"}, nil
		},
		exec: func(_ context.Context, ip string, _ connectivity.Credentials, script string) (string, error) {
			if ip != "10.0.0.20" {
				t.Fatalf("unexpected ip %q", ip)
			}
			ran = append(ran, script)
			if strings.Contains(script, "docker inspect") {
				return "true\n", nil
			}
			return "ok\n", nil
		},
	}

	var logs []string
	out, err := p.ExecuteStream(context.Background(), map[string]any{
		"dockerHostId":  "docker-prod-01",
		"image":         "192.168.2.102/demo/web:v1.0.0",
		"container":     "web-app",
		"ports":         "8080:80, 8443:443",
		"env":           "NODE_ENV=production\nTZ=Asia/Shanghai",
		"volumes":       "/data/logs:/app/logs",
		"network":       "app-net",
		"restartPolicy": "always",
	}, func(line string) { logs = append(logs, line) })
	if err != nil {
		t.Fatalf("ExecuteStream() error = %v", err)
	}
	if out["container"] != "web-app" || out["strategy"] != "docker" {
		t.Fatalf("unexpected output: %#v", out)
	}
	if len(ran) != 4 {
		t.Fatalf("expected 4 remote commands (login, pull, run, inspect), got %d: %#v", len(ran), ran)
	}
	if !strings.Contains(ran[0], "docker login") || !strings.Contains(ran[0], "--password-stdin") {
		t.Fatalf("expected password-stdin login, got %s", ran[0])
	}
	if !strings.Contains(ran[2], "-p '8080:80'") || !strings.Contains(ran[2], "--network 'app-net'") {
		t.Fatalf("expected ports & network in docker run, got %s", ran[2])
	}
	for _, line := range logs {
		if strings.Contains(line, "s'ecret") {
			t.Fatalf("registry password leaked to logs: %s", line)
		}
	}
}

func TestDeployDockerPluginValidation(t *testing.T) {
	p := deployDockerPlugin{}
	if _, err := p.Execute(context.Background(), map[string]any{
		"dockerHostId": "h1",
		"image":        "nginx:latest",
		"container":    "bad;rm -rf /",
	}); err == nil {
		t.Fatal("expected invalid container name to be rejected")
	}
	if _, err := p.Execute(context.Background(), map[string]any{
		"dockerHostId":  "h1",
		"image":         "nginx:latest",
		"container":     "ok-app",
		"restartPolicy": "bogus",
	}); err == nil {
		t.Fatal("expected invalid restartPolicy to be rejected")
	}
}

func TestDeployVMPluginValidation(t *testing.T) {
	p := deployVMPlugin{}
	if _, err := p.Execute(context.Background(), map[string]any{
		"hostIds": []any{"h1"},
	}); err == nil {
		t.Fatal("missing deployCmd should fail")
	}
	if _, err := p.Execute(context.Background(), map[string]any{
		"deployCmd": "echo hi",
	}); err == nil {
		t.Fatal("missing hostIds and hostGroup should fail")
	}
}

func TestDeployDockerAutoRollbackOnHealthFailure(t *testing.T) {
	var ran []string
	p := deployDockerPlugin{
		resolveHost: func(_ context.Context, _ string) (string, string, connectivity.Credentials, error) {
			return "docker-01", "10.0.0.20", connectivity.Credentials{User: "root", Port: 22}, nil
		},
		exec: func(_ context.Context, _ string, _ connectivity.Credentials, script string) (string, error) {
			ran = append(ran, script)
			switch {
			case strings.Contains(script, "{{.Config.Image}}"):
				return "demo/web:v1.0.0\n", nil
			case strings.Contains(script, "{{.State.Running}}"):
				return "false\n", nil
			default:
				return "ok\n", nil
			}
		},
	}

	_, err := p.Execute(context.Background(), map[string]any{
		"dockerHostId": "docker-01",
		"image":        "demo/web:v2.0.0",
		"container":    "web",
		"autoRollback": true,
	})
	if err == nil || !strings.Contains(err.Error(), "已自动回滚至 demo/web:v1.0.0") {
		t.Fatalf("expected auto-rollback error, got %v", err)
	}
	last := ran[len(ran)-1]
	if !strings.Contains(last, "'demo/web:v1.0.0'") {
		t.Fatalf("expected rollback command with previous image, got %s", last)
	}
}

func TestNotifyPlugin(t *testing.T) {
	called := false
	p := notifyPlugin{
		send: func(_ context.Context, ev notify.Event) {
			called = true
			if ev.Title != "发版完成" || ev.Evidence != "v1.2.0 已上线" {
				t.Errorf("unexpected notify event: %#v", ev)
			}
		},
	}
	out, err := p.Execute(context.Background(), map[string]any{
		"title":   "发版完成",
		"message": "v1.2.0 已上线",
	})
	if err != nil || !called || out["notified"] != true {
		t.Fatalf("notify failed: err=%v called=%v out=%#v", err, called, out)
	}
}
