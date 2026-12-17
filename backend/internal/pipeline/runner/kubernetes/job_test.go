package kubernetes

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pcxx/ops-platform/internal/modules/k8s"
)

func TestRunnerCancelDeletesOriginalJob(t *testing.T) {
	for _, deleteStatus := range []int{http.StatusOK, http.StatusForbidden} {
		t.Run(http.StatusText(deleteStatus), func(t *testing.T) {
			var created, deleted bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method {
				case http.MethodPost:
					var job struct {
						Spec struct {
							ActiveDeadlineSeconds int
							Template              struct {
								Spec struct {
									NodeSelector map[string]string
									Tolerations  []k8s.Toleration
									Containers   []struct{ Resources map[string]map[string]string }
								}
							}
						}
					}
					if err := json.NewDecoder(r.Body).Decode(&job); err != nil || job.Spec.ActiveDeadlineSeconds < 1 || job.Spec.ActiveDeadlineSeconds > 30 {
						t.Errorf("unexpected deadline: %v, %v", job, err)
					}
					pod := job.Spec.Template.Spec
					if pod.NodeSelector["pool"] != "ci" || len(pod.Tolerations) != 1 || pod.Tolerations[0].Key != "dedicated" {
						t.Errorf("unexpected scheduling: %+v", pod)
					}
					if len(pod.Containers) != 1 || pod.Containers[0].Resources["limits"]["cpu"] != "4" || pod.Containers[0].Resources["limits"]["memory"] != "1Gi" {
						t.Errorf("unexpected resource limits: %+v", pod.Containers)
					}
					created = true
					w.WriteHeader(http.StatusCreated)
					_, _ = io.WriteString(w, `{"metadata":{"uid":"fixture-uid"}}`)
				case http.MethodDelete:
					var options struct {
						PropagationPolicy string
						Preconditions     struct{ UID string }
					}
					if err := json.NewDecoder(r.Body).Decode(&options); err != nil || options.PropagationPolicy != "Foreground" || options.Preconditions.UID != "fixture-uid" {
						t.Errorf("unexpected deletion options: %v, %v", options, err)
					}
					deleted = true
					w.WriteHeader(deleteStatus)
				default:
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			defer server.Close()
			client, err := k8s.NewClientFromRaw(k8s.RawClusterConn{APIServer: server.URL, Namespace: "ci", Token: "fixture"})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			var lines []string
			profile, err := ParsePodProfile(`{"nodeSelector":{"pool":"ci"},"tolerations":[{"key":"dedicated","operator":"Exists","effect":"NoSchedule"}],"limits":{"cpu":"4"}}`)
			if err != nil {
				t.Fatal(err)
			}
			job, err := (Runner{Client: client, Namespace: "ci", Profile: profile}).Run(ctx, "fixture:local", func(line string) {
				lines = append(lines, line)
				cancel()
			})
			if !errors.Is(err, context.Canceled) || !created || !deleted || job == "" {
				t.Fatalf("job=%q created=%t deleted=%t err=%v", job, created, deleted, err)
			}
			if reported := strings.Contains(strings.Join(lines, "\n"), "清理 Job ci/"+job+" 失败"); reported != (deleteStatus == http.StatusForbidden) {
				t.Fatalf("unexpected cleanup log: %v", lines)
			}
		})
	}
}

func TestParsePodProfileRejectsUnsupportedFields(t *testing.T) {
	for _, raw := range []string{`{"hostNetwork":true}`, `{"tolerations":[{"effectTypo":"NoSchedule"}]}`, `{"limits":{"gpu":"1"}}`, `{} {}`} {
		if _, err := ParsePodProfile(raw); err == nil {
			t.Errorf("unexpected valid profile: %s", raw)
		}
	}
}
