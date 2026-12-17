package builtin

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/pcxx/ops-platform/internal/modules/catalog"
	"github.com/pcxx/ops-platform/internal/pipeline/plugins"
)

type gitBranch struct{ catalog *catalog.Service }

func RegisterGitBranch(reg *plugins.Registry, svc *catalog.Service) error {
	p := gitBranch{catalog: svc}
	if err := reg.Register(p); err != nil {
		return err
	}
	return reg.Describe(p.Name(), p.Version(), "校验服务目录 Git 仓库中存在指定分支", "Git")
}
func (gitBranch) Name() string    { return "git-branch-check" }
func (gitBranch) Version() string { return "v1" }
func (p gitBranch) Execute(ctx context.Context, input map[string]any) (map[string]any, error) {
	serviceID, _ := input["serviceId"].(string)
	branch, _ := input["branch"].(string)
	if strings.TrimSpace(serviceID) == "" || strings.TrimSpace(branch) == "" {
		return nil, fmt.Errorf("需要 serviceId 和 branch")
	}
	if _, err := p.catalog.Find(ctx, serviceID); err != nil {
		return nil, err
	}
	branches, err := p.catalog.ListBranches(ctx, serviceID, "")
	if err != nil {
		return nil, err
	}
	if !slices.Contains(branches, branch) {
		return nil, fmt.Errorf("指定的 Git 分支不存在")
	}
	return map[string]any{"branch": branch}, nil
}
