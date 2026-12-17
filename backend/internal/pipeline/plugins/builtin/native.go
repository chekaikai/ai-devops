package builtin

import (
	"context"
	"fmt"

	"github.com/pcxx/ops-platform/internal/pipeline/plugins"
	"github.com/pcxx/ops-platform/internal/ports"
)

type nativeBuild struct {
	engine  ports.BuildEngine
	resolve func(context.Context, map[string]any) (*ports.BuildSpec, error)
}

func RegisterNativeBuild(reg *plugins.Registry, engine ports.BuildEngine, resolve func(context.Context, map[string]any) (*ports.BuildSpec, error)) error {
	plugin := nativeBuild{engine: engine, resolve: resolve}
	if err := reg.Register(plugin); err != nil {
		return err
	}
	return reg.Describe(plugin.Name(), plugin.Version(), "从服务目录检出代码，构建并推送镜像", "镜像构建")
}
func (nativeBuild) Name() string    { return "image-build" }
func (nativeBuild) Version() string { return "v1" }
func (p nativeBuild) Execute(ctx context.Context, input map[string]any) (map[string]any, error) {
	return p.ExecuteStream(ctx, input, func(string) {})
}
func (p nativeBuild) ExecuteStream(ctx context.Context, input map[string]any, log func(string)) (map[string]any, error) {
	spec, err := p.resolve(ctx, input)
	if err != nil {
		return nil, err
	}
	if spec == nil {
		return nil, fmt.Errorf("服务没有构建配置")
	}
	output := map[string]any{}
	spec.RecordBuild = func(commit, digest string) error {
		output["commit"] = commit
		output["digest"] = digest
		output["image"] = spec.Destination + "@" + digest
		output[plugins.OutputArtifacts] = []map[string]any{{"kind": "image", "name": spec.Destination, "ref": output["image"], "digest": digest}}
		return nil
	}
	if err := p.engine.Run(ctx, *spec, log); err != nil {
		return nil, err
	}
	return output, nil
}
