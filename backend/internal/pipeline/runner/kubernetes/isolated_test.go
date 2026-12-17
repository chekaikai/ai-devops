package kubernetes

import (
	"context"
	"github.com/pcxx/ops-platform/internal/modules/k8s"
	"os"
	"strings"
	"testing"
	"time"
)

func TestRestrictedRunner(t *testing.T) {
	path := os.Getenv("PIPELINE_E2E_KUBECONFIG")
	ns := os.Getenv("PIPELINE_E2E_RUNNER_NAMESPACE")
	if path == "" || ns == "" {
		t.Skip("requires isolated Runner namespace")
	}
	cfg, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	c, err := k8s.NewClientFromRaw(k8s.RawClusterConn{Kubeconfig: string(cfg)})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Second)
	defer cancel()
	r := Runner{Namespace: ns, ClientForJob: func(ctx context.Context) (*k8s.Client, error) { return c.RunnerClient(ctx, ns) }}
	lines := []string{}
	_, err = r.RunSpec(ctx, StepSpec{Image: "maven:3.9-eclipse-temurin-17", Env: map[string]string{"FIXTURE": "mounted"}, Command: []string{"/bin/sh", "-ec", `test "$FIXTURE" = mounted && test ! -e /var/run/secrets/kubernetes.io/serviceaccount/token && mvn -version`}}, func(s string) { lines = append(lines, s) })
	if err != nil || !strings.Contains(strings.Join(lines, " "), "Apache Maven") {
		t.Fatalf("runner: %v %q", err, lines)
	}
}
