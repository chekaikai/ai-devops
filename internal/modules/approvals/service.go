package approvals

import (
	"context"

	"github.com/pcxx/ops-platform/internal/apperr"
)

// View 是审批单的对外表示。
type View struct {
	ID              string  `json:"id"`
	ReleaseID       string  `json:"releaseId"`
	Status          string  `json:"status"`
	ServiceName     string  `json:"serviceName"`
	ServiceKey      string  `json:"serviceKey"`
	Env             string  `json:"env"`
	Version         string  `json:"version"`
	ReleaseStatus   string  `json:"releaseStatus"`
	RequestedByID   string  `json:"requestedById"`
	RequestedByName string  `json:"requestedByName"`
	DecidedByName   *string `json:"decidedByName"`
	Comment         string  `json:"comment"`
	DecidedAt       *string `json:"decidedAt"`
	CreatedAt       string  `json:"createdAt"`
}

// ListResult 是审批列表的响应体。
type ListResult struct {
	Items        []View `json:"items"`
	PendingCount int    `json:"pendingCount"`
}

// Service 提供审批单的只读查询。决策逻辑在 releases.Service。
type Service struct {
	repo *Repository
}

func NewService(repo *Repository) *Service { return &Service{repo: repo} }

// List 返回审批列表与待办数量。
func (s *Service) List(ctx context.Context, status string) (ListResult, error) {
	if status != "" && status != StatusPending && status != StatusApproved && status != StatusRejected {
		return ListResult{}, apperr.Validation("status 只能是 pending / approved / rejected", nil)
	}

	rows, err := s.repo.List(ctx, status)
	if err != nil {
		return ListResult{}, err
	}
	pending, err := s.repo.CountPending(ctx)
	if err != nil {
		return ListResult{}, err
	}

	items := make([]View, 0, len(rows))
	for _, row := range rows {
		view := View{
			ID:              row.ID,
			ReleaseID:       row.ReleaseID,
			Status:          row.Status,
			ServiceName:     row.ServiceName,
			ServiceKey:      row.ServiceKey,
			Env:             row.Env,
			Version:         row.Version,
			ReleaseStatus:   row.ReleaseStatus,
			RequestedByID:   row.RequestedBy,
			RequestedByName: row.RequestedByName,
			Comment:         row.Comment,
			CreatedAt:       row.CreatedAt,
		}
		view.DecidedByName = nullable(row.DecidedByName)
		view.DecidedAt = nullable(row.DecidedAt)
		items = append(items, view)
	}
	return ListResult{Items: items, PendingCount: pending}, nil
}

// PendingCount 供仪表盘聚合。
func (s *Service) PendingCount(ctx context.Context) (int, error) {
	return s.repo.CountPending(ctx)
}

func nullable(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
