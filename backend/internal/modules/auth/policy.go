package auth

import (
	"github.com/pcxx/ops-platform/internal/apperr"
	"github.com/pcxx/ops-platform/internal/identity"
)

// AssertNotSelfApproval 是职责分离（SoD）规则：提交人不能审批自己提交的单子。
//
// 这条规则放在这里而不是 HTTP 中间件里，是因为它属于领域规则：
// 无论从 Web、定时任务还是 CLI 触发审批，都必须成立。
//
// 管理员是唯一例外：小团队里管理员常同时提交与审批，硬性拦截会让发布单永久卡住。
// 豁免不是静默放行——调用方必须在审计里标注「管理员自审」，保证事后可追溯。
// 审批人（approver）与运维（operator）仍然受完整约束。
func AssertNotSelfApproval(requesterID, approverID string, approverRole identity.Role) error {
	if requesterID == approverID && approverRole != identity.RoleAdmin {
		return apperr.Forbidden("不能审批自己提交的发布单")
	}
	return nil
}

// IsSelfApproval 供调用方判断是否需要额外的审计标注。
func IsSelfApproval(requesterID, approverID string) bool {
	return requesterID != "" && requesterID == approverID
}
