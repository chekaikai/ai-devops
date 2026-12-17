package plugins

import (
	"fmt"
	"sort"
	"strings"
	"sync"
)

// Registry 保存「已安装」的插件。
//
// 同一个名字允许多个版本并存：流水线配置里只写插件名时用最新版本，
// 写 name@version 可以固定版本，避免升级插件把历史流水线的行为改掉。
type Registry struct {
	mu    sync.RWMutex
	items map[string]map[string]entry
}

type entry struct {
	meta   Metadata
	plugin Plugin
}

func NewRegistry() *Registry {
	return &Registry{items: make(map[string]map[string]entry)}
}

// Register 注册一个插件。名字为空、版本为空、重复注册同名同版本都会失败：
// 静默覆盖会让「我明明改了插件却没生效」这类问题极难排查。
func (r *Registry) Register(p Plugin) error {
	if p == nil {
		return fmt.Errorf("插件不能为空")
	}
	name := strings.TrimSpace(p.Name())
	version := strings.TrimSpace(p.Version())
	if name == "" {
		return fmt.Errorf("插件名不能为空")
	}
	if version == "" {
		return fmt.Errorf("插件 %s 的版本不能为空", name)
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.items[name] == nil {
		r.items[name] = make(map[string]entry)
	}
	if _, exists := r.items[name][version]; exists {
		return fmt.Errorf("插件 %s@%s 已注册", name, version)
	}
	r.items[name][version] = entry{
		meta:   Metadata{Name: name, Version: version},
		plugin: p,
	}
	return nil
}

// Describe 补充插件的展示信息（描述、分类）。未注册的插件返回错误。
func (r *Registry) Describe(name, version, description, category string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	versions, ok := r.items[name]
	if !ok {
		return fmt.Errorf("插件 %s 未注册", name)
	}
	e, ok := versions[version]
	if !ok {
		return fmt.Errorf("插件 %s@%s 未注册", name, version)
	}
	e.meta.Description = description
	e.meta.Category = category
	versions[version] = e
	return nil
}

// Resolve 按 "name" 或 "name@version" 解析插件。
// 只写名字时取最新版本（按字符串排序，版本号约定写成 v1 / v2 或 1.0.0）。
func (r *Registry) Resolve(ref string) (Plugin, Metadata, error) {
	name, version := ref, ""
	if i := strings.LastIndex(ref, "@"); i > 0 {
		name, version = ref[:i], ref[i+1:]
	}

	r.mu.RLock()
	defer r.mu.RUnlock()
	versions, ok := r.items[name]
	if !ok {
		return nil, Metadata{}, fmt.Errorf("插件 %q 未注册", ref)
	}
	if version != "" {
		e, ok := versions[version]
		if !ok {
			return nil, Metadata{}, fmt.Errorf("插件 %q 的版本 %q 未注册", name, version)
		}
		return e.plugin, e.meta, nil
	}

	latest := ""
	for v := range versions {
		if v > latest {
			latest = v
		}
	}
	e := versions[latest]
	return e.plugin, e.meta, nil
}

// List 返回全部插件，按分类、名称、版本排序，供 /api/pipelines/plugins 展示。
func (r *Registry) List() []Metadata {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Metadata, 0, len(r.items))
	for _, versions := range r.items {
		for _, e := range versions {
			out = append(out, e.meta)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Category != out[j].Category {
			return out[i].Category < out[j].Category
		}
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].Version < out[j].Version
	})
	return out
}
