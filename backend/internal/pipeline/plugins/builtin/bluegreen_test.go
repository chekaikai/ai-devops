package builtin

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/pcxx/ops-platform/internal/modules/k8s"
)

type trafficFixture struct {
	current       map[string]string
	cancel        context.CancelFunc
	endpoints     []map[string]any
	switches      int
	rejectRestore bool
}

func (f *trafficFixture) ListResources(ctx context.Context, kind k8s.ResourceKind, _, _ string) ([]map[string]any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	switch kind.Kind {
	case "ReplicaSet":
		return []map[string]any{ownedFixture("rs", "Deployment", "target")}, nil
	case "Pod":
		return []map[string]any{ownedFixture("pod", "ReplicaSet", "rs")}, nil
	case "EndpointSlice":
		return f.endpoints, nil
	default:
		return nil, errors.New("unexpected resource")
	}
}

func (f *trafficFixture) SwitchServiceSelector(ctx context.Context, _, _ string, from, to map[string]string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if f.rejectRestore && f.switches == 1 {
		f.current = map[string]string{"app": "another-release"}
	}
	if !reflect.DeepEqual(f.current, from) {
		return errors.New("selector precondition failed")
	}
	f.current = to
	f.switches++
	if f.cancel != nil && f.switches == 1 {
		f.cancel()
	}
	return nil
}

func ownedFixture(uid, kind, owner string) map[string]any {
	return map[string]any{"metadata": map[string]any{
		"uid": uid, "labels": map[string]any{"app": "green"},
		"ownerReferences": []any{map[string]any{"uid": owner, "kind": kind, "controller": true}},
	}}
}
func endpointFixture(uid string, ready bool) map[string]any {
	return map[string]any{"conditions": map[string]any{"ready": ready}, "targetRef": map[string]any{"kind": "Pod", "uid": uid}}
}

func TestBlueGreenEndpointVerification(t *testing.T) {
	previous := map[string]string{"app": "blue"}
	next := map[string]string{"app": "green"}
	cases := []struct {
		name           string
		cancel, reject bool
		want           string
		switches       int
	}{
		{name: "ready endpoints", want: "green", switches: 1},
		{name: "cancellation restores", cancel: true, want: "blue", switches: 2},
		{name: "concurrent selector preserved", cancel: true, reject: true, want: "another-release", switches: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			f := trafficFixture{current: previous, rejectRestore: tc.reject, endpoints: []map[string]any{{"endpoints": []any{endpointFixture("pod", true)}}}}
			if tc.cancel {
				f.cancel = cancel
			}
			err := switchBlueGreen(ctx, &f, "ci", "app", "target", previous, next, func(string) {})
			if (err != nil) != tc.cancel || f.current["app"] != tc.want || f.switches != tc.switches {
				t.Fatalf("err=%v selector=%v switches=%d", err, f.current, f.switches)
			}
		})
	}
}

func TestReadyEndpointsRejectUnrelatedPods(t *testing.T) {
	targets := map[string]bool{"candidate": true}
	slices := []map[string]any{{"endpoints": []any{endpointFixture("candidate", true), endpointFixture("stable", true)}}}
	if readyEndpointsMatch(slices, targets) {
		t.Fatal("accepted endpoints still serving the stable Deployment")
	}
	slices[0]["endpoints"] = []any{endpointFixture("candidate", false)}
	if readyEndpointsMatch(slices, targets) {
		t.Fatal("accepted unready endpoint")
	}
}
