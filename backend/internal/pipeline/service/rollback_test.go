package service

import (
	"github.com/pcxx/ops-platform/internal/pipeline/model"
	"testing"
)

func TestRollbackSnapshot(t *testing.T) {
	old := &model.Execution{ID: "old", Status: model.StatusSuccess, Snapshot: model.Definition{Stages: []model.Stage{{Steps: []model.Step{{Key: "gate", Approval: true}, {Key: "build", Plugin: "image-build"}}}}}}
	step := &model.StepExecution{Status: model.StatusSuccess, Plugin: "deploy-rolling", Output: map[string]any{"image": "repo/app:new", "previousImage": "repo/app:old", "previousReplicas": float64(0), "uid": "abc", "generation": "18", "namespace": "test", "deployment": "app", "clusterId": "cluster"}}
	d, err := rollbackDefinition(old, step)
	if err != nil {
		t.Fatal(err)
	}
	restore := d.StepByKey()["restore"]
	if len(d.StepByKey()) != 1 || !restore.Approval || restore.Input["image"] != "repo/app:old" || restore.Input["restoreReplicas"] != "0" || restore.Input["expectedGeneration"] != "18" {
		t.Fatalf("%+v", restore)
	}
	delete(step.Output, "uid")
	if _, err := rollbackDefinition(old, step); err == nil {
		t.Fatal("accepted missing workload identity")
	}
}
