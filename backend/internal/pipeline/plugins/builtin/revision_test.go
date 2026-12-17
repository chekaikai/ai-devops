package builtin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/pcxx/ops-platform/internal/modules/k8s"
	runner "github.com/pcxx/ops-platform/internal/pipeline/runner/kubernetes"
)

func TestCanaryHTTPFailureRestoresRevision(t *testing.T) {
	var mu sync.Mutex
	image, n, gen := "repo/app:old", 1, 1
	var probes int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.URL.Path == "/health" {
			probes++
			if image != "repo/app:old" {
				w.WriteHeader(500)
			}
			return
		}
		if r.Method == "PATCH" {
			var ops []struct {
				Op, Path string
				Value    any
			}
			if err := json.NewDecoder(r.Body).Decode(&ops); err != nil || len(ops) != 5 || ops[0].Value != "test-uid" || ops[1].Value != float64(gen) || ops[2].Value != image {
				t.Error("unguarded update")
				w.WriteHeader(409)
				return
			}
			gen++
			image = ops[3].Value.(string)
			n = int(ops[4].Value.(float64))
		}
		fmt.Fprintf(w, `{"metadata":{"generation":%d,"uid":"test-uid"},"spec":{"replicas":%d,"template":{"spec":{"containers":[{"name":"app","image":%q}]}}},"status":{"observedGeneration":%d,"replicas":%d,"readyReplicas":%d,"updatedReplicas":%d,"availableReplicas":%d}}`, gen, n, image, gen, n, n, n, n)
	}))
	defer server.Close()
	client, err := k8s.NewClientFromRaw(k8s.RawClusterConn{APIServer: server.URL, Token: "test"})
	if err != nil {
		t.Fatal(err)
	}
	p := deployment{strategy: "canary", resolve: func(context.Context, string) (*k8s.Client, string, error) { return client, "test", nil }}
	input := map[string]any{"image": "repo/app:new", "replicas": float64(2), "clusterId": "test", "deployment": "app", "namespace": "test", "autoRollback": true, "healthUrl": server.URL + "/health"}
	_, err = p.Execute(context.Background(), input)
	mu.Lock()
	if err == nil || !strings.Contains(err.Error(), "500") || image != "repo/app:old" || n != 1 || gen != 3 || probes != 4 {
		t.Errorf("err=%v image=%s n=%d gen=%d probes=%d", err, image, n, gen, probes)
	}
	mu.Unlock()
	input["expectedUID"] = "test-uid"
	input["expectedImage"] = "repo/app:old"
	input["expectedGeneration"] = strconv.Itoa(1)
	if _, err = p.Execute(context.Background(), input); err == nil || !strings.Contains(err.Error(), "部署已变化") {
		t.Errorf("stale revision accepted: %v", err)
	}
}

func TestToolPresets(t *testing.T) {
	for name, args := range map[string]map[string]any{
		"maven": {}, "gradle": {}, "npm": {}, "helm": {"action": "template", "chart": "./chart", "namespace": "test", "release": "app"},
		"sonarqube": {"projectKey": "app", "serverUrl": "https://sonar.example.com"},
		"buildkit":  {"address": "tcp://buildkit:1234", "destination": "registry.example.com/app:v1"},
	} {
		var spec runner.StepSpec
		if err := configureTool(name, args, &spec); err != nil || len(spec.Command) < 2 {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if configureTool("helm", map[string]any{"action": "upgrade", "chart": "./chart", "namespace": "test", "release": "app"}, &runner.StepSpec{}) == nil {
		t.Fatal("upgrade without credential")
	}
}
