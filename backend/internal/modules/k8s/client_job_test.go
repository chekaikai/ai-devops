package k8s

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCreateJobPullSecret(t *testing.T) {
	var job struct {
		Spec struct {
			Template struct {
				Spec struct {
					ImagePullSecrets             []struct{ Name string }
					AutomountServiceAccountToken *bool
				}
			}
		}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/apis/batch/v1/namespaces/ci/jobs" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&job); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"metadata":{"uid":"job-uid"}}`)
	}))
	defer server.Close()
	client, err := NewClientFromRaw(RawClusterConn{APIServer: server.URL, Namespace: "ci", Token: "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	disabled := false
	uid, err := client.CreateJob(context.Background(), JobSpec{Name: "job", ImagePullSecrets: []string{"registry-pull"}, AutomountServiceAccountToken: &disabled})
	if err != nil || uid != "job-uid" {
		t.Fatalf("job uid=%q err=%v", uid, err)
	}
	pod := job.Spec.Template.Spec
	if len(pod.ImagePullSecrets) != 1 || pod.ImagePullSecrets[0].Name != "registry-pull" {
		t.Fatalf("imagePullSecrets=%v", pod.ImagePullSecrets)
	}
	if pod.AutomountServiceAccountToken == nil || *pod.AutomountServiceAccountToken {
		t.Fatal("service account token must stay disabled")
	}
}
