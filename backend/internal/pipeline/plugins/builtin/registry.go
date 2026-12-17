package builtin

import (
	"context"
	"fmt"
	"strings"

	"github.com/pcxx/ops-platform/internal/modules/registries"
	"github.com/pcxx/ops-platform/internal/pipeline/plugins"
)

type imageCheck struct {
	verify func(context.Context, string, string) (registries.ImageCheck, error)
}

func RegisterImageCheck(reg *plugins.Registry, svc *registries.Service) error {
	plugin := imageCheck{verify: svc.VerifyImage}
	if err := reg.Register(plugin); err != nil {
		return err
	}
	return reg.Describe(plugin.Name(), plugin.Version(), "核对已登记仓库中的镜像 tag 或摘要", "镜像仓库")
}

func (imageCheck) Name() string    { return "registry-image-check" }
func (imageCheck) Version() string { return "v1" }
func (p imageCheck) Execute(ctx context.Context, input map[string]any) (map[string]any, error) {
	id, _ := input["registryId"].(string)
	image, _ := input["image"].(string)
	if strings.TrimSpace(id) == "" || strings.TrimSpace(image) == "" {
		return nil, fmt.Errorf("需要 registryId 和 image")
	}
	check, err := p.verify(ctx, id, image)
	if err != nil {
		return nil, err
	}
	if !check.Checked || !check.Found {
		return nil, fmt.Errorf("镜像未通过核对：%s", check.Detail)
	}
	return map[string]any{"image": image, "found": true}, nil
}
