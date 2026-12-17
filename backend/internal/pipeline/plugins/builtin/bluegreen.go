package builtin

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/pcxx/ops-platform/internal/modules/k8s"
)

var endpointSliceKind = k8s.ResourceKind{Group: "discovery.k8s.io", Version: "v1", Kind: "EndpointSlice", Segment: "endpointslices", Namespaced: true}
var replicaSetKind = k8s.ResourceKind{Group: "apps", Version: "v1", Kind: "ReplicaSet", Segment: "replicasets", Namespaced: true}
var podKind = k8s.ResourceKind{Version: "v1", Kind: "Pod", Segment: "pods", Namespaced: true}

type blueGreenClient interface {
	ListResources(context.Context, k8s.ResourceKind, string, string) ([]map[string]any, error)
	SwitchServiceSelector(context.Context, string, string, map[string]string, map[string]string) error
}

func switchBlueGreen(ctx context.Context, client blueGreenClient, namespace, service, uid string, previous, next map[string]string, log func(string)) error {
	// Collect target identities before touching traffic, including RBAC checks.
	sets, err := client.ListResources(ctx, replicaSetKind, namespace, "")
	if err != nil {
		return err
	}
	ownedSets := map[string]bool{}
	for _, set := range sets {
		if ownerUID(set, "Deployment") == uid {
			metadata, _ := set["metadata"].(map[string]any)
			if id, ok := metadata["uid"].(string); ok && id != "" {
				ownedSets[id] = true
			}
		}
	}
	pods, err := client.ListResources(ctx, podKind, namespace, "")
	if err != nil {
		return err
	}
	targets := map[string]bool{}
	for _, pod := range pods {
		metadata, _ := pod["metadata"].(map[string]any)
		labels, _ := metadata["labels"].(map[string]any)
		if !labelsMatch(labels, next) {
			continue
		}
		id, _ := metadata["uid"].(string)
		if id == "" || !ownedSets[ownerUID(pod, "ReplicaSet")] {
			return fmt.Errorf("nextSelector 同时匹配其他工作负载的 Pod")
		}
		targets[id] = true
	}
	if len(targets) == 0 {
		return fmt.Errorf("未找到候选 Deployment 的 Pod")
	}
	if err := client.SwitchServiceSelector(ctx, namespace, service, previous, next); err != nil {
		return err
	}
	log("已切换 Service selector，等待 EndpointSlice 收敛")
	verify, cancel := context.WithTimeout(ctx, 20*time.Second)
	err = waitForEndpoints(verify, client, namespace, service, targets, time.Second)
	cancel()
	if err == nil {
		log("Service 已指向候选 Deployment 的就绪 Pod")
		return nil
	}

	restore, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer stop()
	if restoreErr := client.SwitchServiceSelector(restore, namespace, service, next, previous); restoreErr != nil {
		return errors.Join(err, fmt.Errorf("恢复 Service %s/%s selector 失败：%w", namespace, service, restoreErr))
	}
	log("端点验证失败，已恢复原 Service selector")
	return fmt.Errorf("端点验证失败，已恢复原 Service selector：%w", err)
}

func waitForEndpoints(ctx context.Context, client blueGreenClient, namespace, service string, targets map[string]bool, poll time.Duration) error {
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	for {
		slices, err := client.ListResources(ctx, endpointSliceKind, namespace, "kubernetes.io/service-name="+service)
		if err != nil {
			return err
		}
		if readyEndpointsMatch(slices, targets) {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("等待 Service 的候选端点就绪：%w", ctx.Err())
		case <-ticker.C:
		}
	}
}

func readyEndpointsMatch(slices []map[string]any, targets map[string]bool) bool {
	found := false
	for _, slice := range slices {
		endpoints, _ := slice["endpoints"].([]any)
		for _, raw := range endpoints {
			endpoint, _ := raw.(map[string]any)
			conditions, _ := endpoint["conditions"].(map[string]any)
			if conditions["ready"] != true {
				continue
			}
			ref, _ := endpoint["targetRef"].(map[string]any)
			id, _ := ref["uid"].(string)
			if ref["kind"] != "Pod" || !targets[id] {
				return false
			}
			found = true
		}
	}
	return found
}

func ownerUID(object map[string]any, kind string) string {
	metadata, _ := object["metadata"].(map[string]any)
	refs, _ := metadata["ownerReferences"].([]any)
	for _, ref := range refs {
		owner, _ := ref.(map[string]any)
		if owner["kind"] == kind && owner["controller"] == true {
			id, _ := owner["uid"].(string)
			return id
		}
	}
	return ""
}

func labelsMatch(labels map[string]any, selector map[string]string) bool {
	for key, want := range selector {
		if labels[key] != want {
			return false
		}
	}
	return true
}
