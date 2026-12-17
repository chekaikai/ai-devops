package plugins

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

type stubPlugin struct {
	name    string
	version string
	fn      func(context.Context) error
}

func (s stubPlugin) Name() string    { return s.name }
func (s stubPlugin) Version() string { return s.version }
func (s stubPlugin) Execute(ctx context.Context, _ map[string]interface{}) (map[string]interface{}, error) {
	if s.fn != nil {
		return nil, s.fn(ctx)
	}
	return map[string]interface{}{"ok": true}, nil
}

func TestRegistryResolveVersions(t *testing.T) {
	reg := NewRegistry()
	if err := reg.Register(stubPlugin{name: "gitlab", version: "v1"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.Register(stubPlugin{name: "gitlab", version: "v2"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.Describe("gitlab", "v2", "触发 GitLab 流水线", "代码管理"); err != nil {
		t.Fatal(err)
	}

	if _, meta, err := reg.Resolve("gitlab"); err != nil || meta.Version != "v2" {
		t.Fatalf("不带版本应解析到最新版: meta=%+v err=%v", meta, err)
	}
	if _, meta, err := reg.Resolve("gitlab@v1"); err != nil || meta.Version != "v1" {
		t.Fatalf("指定版本解析失败: meta=%+v err=%v", meta, err)
	}
	if _, _, err := reg.Resolve("gitlab@v9"); err == nil {
		t.Fatal("不存在的版本应报错")
	}
	if _, _, err := reg.Resolve("nope"); err == nil {
		t.Fatal("不存在的插件应报错")
	}
	list := reg.List()
	if len(list) != 2 {
		t.Fatalf("List = %+v", list)
	}
	var described bool
	for _, meta := range list {
		if meta.Version == "v2" && meta.Category == "代码管理" && meta.Description != "" {
			described = true
		}
	}
	if !described {
		t.Fatalf("v2 的展示信息未生效: %+v", list)
	}
}

func TestRegistryRejectsDuplicate(t *testing.T) {
	reg := NewRegistry()
	if err := reg.Register(stubPlugin{name: "a", version: "v1"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.Register(stubPlugin{name: "a", version: "v1"}); err == nil {
		t.Fatal("重复注册应报错")
	}
	if err := reg.Register(stubPlugin{name: "", version: "v1"}); err == nil {
		t.Fatal("空名字应报错")
	}
}

func TestManagerIsolatesPanic(t *testing.T) {
	reg := NewRegistry()
	if err := reg.Register(stubPlugin{name: "boom", version: "v1", fn: func(context.Context) error {
		panic("插件内部 panic")
	}}); err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(reg, time.Second, nil)
	if _, err := mgr.Execute(context.Background(), "boom", nil, time.Second, nil); err == nil ||
		!strings.Contains(err.Error(), "panic") {
		t.Fatalf("panic 应被隔离成错误，实际 %v", err)
	}
}

func TestManagerTimeout(t *testing.T) {
	reg := NewRegistry()
	if err := reg.Register(stubPlugin{name: "slow", version: "v1", fn: func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	}}); err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(reg, 20*time.Millisecond, nil)
	start := time.Now()
	_, err := mgr.Execute(context.Background(), "slow", nil, 20*time.Millisecond, nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want DeadlineExceeded", err)
	}
	if time.Since(start) > time.Second {
		t.Fatalf("超时未生效，耗时 %v", time.Since(start))
	}
}

func TestManagerResolveUnknown(t *testing.T) {
	mgr := NewManager(NewRegistry(), time.Second, nil)
	_, err := mgr.Execute(context.Background(), "missing", nil, time.Second, nil)
	if !errors.Is(err, ErrPluginNotFound) {
		t.Fatalf("err = %v, want ErrPluginNotFound", err)
	}
	if _, err := mgr.Resolve("missing"); !errors.Is(err, ErrPluginNotFound) {
		t.Fatalf("Resolve err = %v", err)
	}
}
