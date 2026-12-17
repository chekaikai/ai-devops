package kubernetes

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/pcxx/ops-platform/internal/modules/k8s"
)

// PodProfile is controlled by the platform operator and applies to every Runner Job.
type PodProfile struct {
	NodeSelector map[string]string `json:"nodeSelector"`
	Tolerations  []k8s.Toleration  `json:"tolerations"`
	Requests     map[string]string `json:"requests"`
	Limits       map[string]string `json:"limits"`
}

func ParsePodProfile(raw string) (PodProfile, error) {
	var profile PodProfile
	if strings.TrimSpace(raw) == "" {
		return profile, nil
	}
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&profile); err != nil {
		return profile, fmt.Errorf("PIPELINE_RUNNER_POD_PROFILE: %w", err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return profile, fmt.Errorf("PIPELINE_RUNNER_POD_PROFILE 只能包含一个 JSON 对象")
	}
	for _, resources := range []map[string]string{profile.Requests, profile.Limits} {
		for resource, quantity := range resources {
			if (resource != "cpu" && resource != "memory") || strings.TrimSpace(quantity) != quantity || quantity == "" {
				return profile, fmt.Errorf("PIPELINE_RUNNER_POD_PROFILE 仅接受非空的 cpu 和 memory 配额")
			}
		}
	}
	return profile, nil
}

func (p PodProfile) resources() map[string]map[string]string {
	requests := map[string]string{"cpu": "100m", "memory": "128Mi"}
	limits := map[string]string{"cpu": "2", "memory": "1Gi"}
	for key, value := range p.Requests {
		requests[key] = value
	}
	for key, value := range p.Limits {
		limits[key] = value
	}
	return map[string]map[string]string{"requests": requests, "limits": limits}
}
