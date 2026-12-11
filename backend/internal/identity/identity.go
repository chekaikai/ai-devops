// Package identity 定义「谁在操作」这一跨模块的最小概念。
//
// 单独成包而不是塞进 httpapi，是为了让领域模块可以依赖「用户与角色」，
// 而不必依赖 HTTP 层——否则领域层又会像 Node 版那样反向依赖传输层。
package identity

// Role 是权限角色。顺序即权限由低到高，便于比较。
type Role string

const (
	RoleViewer   Role = "viewer"
	RoleApprover Role = "approver"
	RoleOperator Role = "operator"
	RoleAdmin    Role = "admin"
)

// User 是认证通过后的操作者。
type User struct {
	ID    string `json:"id"`
	Email string `json:"email"`
	Name  string `json:"name"`
	Role  Role   `json:"role"`
}

// CanWrite 表示可以执行变更操作（增删改主机、创建发布单、下发配置）。
func (r Role) CanWrite() bool {
	return r == RoleAdmin || r == RoleOperator
}

// CanApprove 表示可以审批发布单。
func (r Role) CanApprove() bool {
	return r == RoleAdmin || r == RoleApprover
}

// Valid 用于校验来自数据库或令牌的角色值是否合法。
func (r Role) Valid() bool {
	switch r {
	case RoleViewer, RoleApprover, RoleOperator, RoleAdmin:
		return true
	}
	return false
}

func (r Role) Label() string {
	switch r {
	case RoleAdmin:
		return "管理员"
	case RoleOperator:
		return "运维"
	case RoleApprover:
		return "审批人"
	case RoleViewer:
		return "只读"
	}
	return string(r)
}
