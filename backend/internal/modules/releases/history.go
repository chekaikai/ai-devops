package releases

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"github.com/pcxx/ops-platform/internal/apperr"
	"github.com/pcxx/ops-platform/internal/httpapi"
)

type deliveryRecord struct {
	ID        string `json:"id"`
	Source    string `json:"source"`
	Name      string `json:"name"`
	Env       string `json:"env"`
	Version   string `json:"version"`
	Status    string `json:"status"`
	Actor     string `json:"actor"`
	CreatedAt string `json:"createdAt"`
	DryRun    bool   `json:"dryRun"`
	Rollback  bool   `json:"rollback"`
}

// One record per execution, even when several deployment steps share a DAG.
// Never expose input JSON, variables or credentials in the history projection.
func (r *Repository) history(ctx context.Context, source, keyword string, page int) ([]deliveryRecord, bool, error) {
	const q = `SELECT * FROM (
 SELECT r.id,'quick' AS source,s.name,r.env,r.version,r.status,r.requested_by_name AS actor,r.created_at,r.dry_run,COALESCE(r.rollback_from,'')<>'' AS is_rollback
 FROM releases r JOIN services s ON s.id=r.service_id
 UNION ALL
 SELECT e.id,'pipeline',e.pipeline_name,'',CONCAT('v',e.version),e.status,e.actor,e.created_at,0,e.trigger_type='rollback'
 FROM pipeline_executions e WHERE EXISTS (
 SELECT 1 FROM step_executions st WHERE st.execution_id=e.id AND
 (st.plugin LIKE 'deploy-%' OR SUBSTRING_INDEX(st.plugin,'@',1)='helm' AND JSON_SEARCH(e.snapshot_json,'one','upgrade',NULL,'$.stages[*].steps[*].input.action') IS NOT NULL))
 ) d WHERE (?='' OR source=?) AND (?='' OR LOCATE(?,name)>0 OR LOCATE(?,actor)>0 OR LOCATE(?,env)>0)
 ORDER BY created_at DESC,source,id DESC LIMIT 21 OFFSET ?`
	rows, err := r.db.QueryContext(ctx, q, source, source, keyword, keyword, keyword, keyword, (page-1)*20)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	items := []deliveryRecord{}
	for rows.Next() {
		var v deliveryRecord
		if err := rows.Scan(&v.ID, &v.Source, &v.Name, &v.Env, &v.Version, &v.Status, &v.Actor, &v.CreatedAt, &v.DryRun, &v.Rollback); err != nil {
			return nil, false, err
		}
		if len(items) == 20 {
			return items, true, nil
		}
		items = append(items, v)
	}
	return items, false, rows.Err()
}
func (h *Handler) history(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	page := 1
	if raw := q.Get("page"); raw != "" {
		var err error
		page, err = strconv.Atoi(raw)
		if err != nil || page < 1 || page > 1000000 {
			return apperr.Validation("页码无效", nil)
		}
	}
	source, keyword := q.Get("source"), strings.TrimSpace(q.Get("keyword"))
	if (source != "" && source != "quick" && source != "pipeline") || len([]rune(keyword)) > 100 {
		return apperr.Validation("筛选条件无效", nil)
	}
	items, more, err := h.svc.repo.history(r.Context(), source, keyword, page)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"items": items, "more": more})
	return nil
}
