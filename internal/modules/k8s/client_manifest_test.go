package k8s

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pcxx/ops-platform/internal/httpx"
)

const multiDocManifest = `apiVersion: apps/v1
kind: Deployment
metadata:
  name: nginx-test
  namespace: test
spec:
  replicas: 1
  template:
    spec:
      containers:
        - name: nginx-test
          image: nginx
---
apiVersion: v1
kind: Service
metadata:
  name: nginx-test
  namespace: test
spec:
  type: ClusterIP
  ports:
    - port: 80
      targetPort: 80
`

func TestDecodeManifestDocs(t *testing.T) {
	docs, err := decodeManifestDocs(multiDocManifest)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(docs) != 2 {
		t.Fatalf("want 2 docs, got %d", len(docs))
	}
	if docs[0]["kind"] != "Deployment" || docs[1]["kind"] != "Service" {
		t.Fatalf("unexpected kinds: %v %v", docs[0]["kind"], docs[1]["kind"])
	}

	// 连续的分隔符会产生空文档，必须被忽略而不是解析失败。
	docs, err = decodeManifestDocs("---\n---\nkind: Service\nmetadata:\n  name: s\n")
	if err != nil {
		t.Fatalf("decode empty docs: %v", err)
	}
	if len(docs) != 1 {
		t.Fatalf("want 1 doc, got %d", len(docs))
	}

	if _, err := decodeManifestDocs("---\n"); err == nil {
		t.Fatal("expected error for empty manifest")
	}
}

func TestPickWorkloadDocs(t *testing.T) {
	docs, err := decodeManifestDocs(multiDocManifest)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	workload, extras, err := pickWorkloadDocs(docs)
	if err != nil {
		t.Fatalf("pick: %v", err)
	}
	if workload["kind"] != "Deployment" {
		t.Fatalf("want Deployment workload, got %v", workload["kind"])
	}
	if len(extras) != 1 || extras[0]["kind"] != "Service" {
		t.Fatalf("want one Service extra, got %v", extras)
	}

	// 两张工作负载文档会让「发布哪一张」变得不确定，必须直接报错。
	dup := strings.Replace(multiDocManifest, "kind: Service", "kind: StatefulSet", 1)
	docs, err = decodeManifestDocs(dup)
	if err != nil {
		t.Fatalf("decode dup: %v", err)
	}
	if _, _, err := pickWorkloadDocs(docs); err == nil {
		t.Fatal("expected error for two workloads")
	}

	// 只有 Service 的 YAML 不能当工作负载发布。
	docs, err = decodeManifestDocs("kind: Service\nmetadata:\n  name: s\n")
	if err != nil {
		t.Fatalf("decode service only: %v", err)
	}
	if _, _, err := pickWorkloadDocs(docs); err == nil {
		t.Fatal("expected error when workload is missing")
	}
}

func TestApplyManifestAppliesWorkloadAndService(t *testing.T) {
	var created, patched []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost:
			created = append(created, r.URL.Path)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte("{}"))
		case http.MethodPatch:
			patched = append(patched, r.URL.Path)
			_, _ = w.Write([]byte("{}"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	hc, err := httpx.New(srv.URL, httpx.Options{})
	if err != nil {
		t.Fatalf("httpx: %v", err)
	}
	client := &Client{http: hc}
	createdWorkload, err := client.ApplyManifest(context.Background(), "test", multiDocManifest, "nginx:v1.0.2", "")
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if !createdWorkload {
		t.Fatal("want workload created")
	}
	want := []string{
		"/apis/apps/v1/namespaces/test/deployments",
		"/api/v1/namespaces/test/services",
	}
	if strings.Join(created, ",") != strings.Join(want, ",") {
		t.Fatalf("unexpected POSTs: %v", created)
	}
	if len(patched) != 0 {
		t.Fatalf("unexpected PATCHes: %v", patched)
	}
}

func TestApplyManifestPatchesExistingService(t *testing.T) {
	var patched []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost:
			if strings.Contains(r.URL.Path, "/services") {
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(`{"reason":"AlreadyExists"}`))
				return
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte("{}"))
		case http.MethodPatch:
			patched = append(patched, r.URL.Path)
			_, _ = w.Write([]byte("{}"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	hc, err := httpx.New(srv.URL, httpx.Options{})
	if err != nil {
		t.Fatalf("httpx: %v", err)
	}
	client := &Client{http: hc}
	if _, err := client.ApplyManifest(context.Background(), "test", multiDocManifest, "nginx:v1.0.2", ""); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if len(patched) != 1 || patched[0] != "/api/v1/namespaces/test/services/nginx-test" {
		t.Fatalf("unexpected PATCHes: %v", patched)
	}
}
