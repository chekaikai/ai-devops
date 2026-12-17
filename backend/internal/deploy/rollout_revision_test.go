package deploy

import (
	"github.com/pcxx/ops-platform/internal/modules/k8s"
	"testing"
)

func TestRolloutRejectsReadyOldPod(t *testing.T) {
	st := k8s.RolloutStatus{Generation: 2, ObservedGeneration: 2, SpecReplicas: 1, ActualReplicas: 2, UpdatedReplicas: 1, ReadyReplicas: 1, AvailableReplicas: 1}
	if rolloutReady(st) {
		t.Fatal("old pod counted as updated")
	}
	st.ActualReplicas = 1
	if !rolloutReady(st) {
		t.Fatal("complete rollout rejected")
	}
	st.ObservedGeneration = 1
	if rolloutReady(st) {
		t.Fatal("stale status accepted")
	}
	if rolloutReady(k8s.RolloutStatus{}) {
		t.Fatal("zero replicas accepted")
	}
}
