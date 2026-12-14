package auth

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/pcxx/ops-platform/internal/apperr"
	"github.com/pcxx/ops-platform/internal/config"
	"github.com/pcxx/ops-platform/internal/httpapi"
	"github.com/pcxx/ops-platform/internal/identity"
)

// Handler 是 auth 模块的 HTTP 入口。
type Handler struct {
	svc    *Service
	cfg    config.Auth
	secure bool
	guard  *loginGuard
}

// NewHandler 构造鉴权处理器。cookieSecure 决定 refresh cookie 是否带 Secure：
// 纯 HTTP 入口必须传 false，否则浏览器拒收该 cookie，刷新页面就掉登录。
func NewHandler(svc *Service, cfg config.Auth, cookieSecure bool) *Handler {
	return &Handler{svc: svc, cfg: cfg, secure: cookieSecure, guard: newLoginGuard()}
}

// Routes 只挂载本模块路由。登录/刷新/登出是公开接口，
// /me 需要已登录，因此在模块内部单独套一层鉴权。
func (h *Handler) Routes() chi.Router {
	r := chi.NewRouter()

	r.Post("/login", httpapi.Wrap(h.login))
	r.Post("/refresh", httpapi.Wrap(h.refresh))
	r.Post("/logout", httpapi.Wrap(h.logout))

	r.Group(func(protected chi.Router) {
		protected.Use(RequireAuth(h.svc))
		protected.Get("/me", httpapi.Wrap(h.me))
		// 改自己的密码：任何已登录角色都可用，不需要管理员权限。
		protected.Post("/password", httpapi.Wrap(h.changePassword))
	})

	return r
}

type loginRequest struct {
	// Account 是登录账号（邮箱 @ 前缀或完整邮箱）；Email 仅为兼容旧客户端保留。
	Account  string `json:"account"`
	Email    string `json:"email"`
	Password string `json:"password"`
}

type userPayload struct {
	ID       string `json:"id"`
	Email    string `json:"email"`
	Name     string `json:"name"`
	Role     string `json:"role"`
	RoleName string `json:"roleLabel"`
}

type loginResponse struct {
	AccessToken string      `json:"accessToken"`
	User        userPayload `json:"user"`
}

func (h *Handler) login(w http.ResponseWriter, r *http.Request) error {
	var req loginRequest
	if err := httpapi.DecodeJSON(r, &req); err != nil {
		return err
	}

	account := strings.TrimSpace(req.Account)
	if account == "" {
		account = strings.TrimSpace(req.Email)
	}
	if account == "" || req.Password == "" {
		return apperr.Validation("请输入账号和密码", nil)
	}

	// 登录失败锁定：账号维度 5 次、IP 维度 30 次，窗口与锁定时长均为 15 分钟。
	// 账号维度是主防线；IP 维度只是抬高批量撞库的成本。
	now := time.Now()
	accountKey := "account:" + strings.ToLower(account)
	ipKey := "ip:" + clientIP(r)
	if wait := h.guard.blocked([]string{accountKey, ipKey}, now); wait > 0 {
		seconds := int(wait.Round(time.Second).Seconds())
		if seconds < 1 {
			seconds = 1
		}
		w.Header().Set("Retry-After", strconv.Itoa(seconds))
		return apperr.RateLimited(fmt.Sprintf("登录失败次数过多，请 %d 秒后再试", seconds))
	}

	session, err := h.svc.Login(r.Context(), account, req.Password)
	if err != nil {
		if isInvalidCredentials(err) {
			h.guard.fail(accountKey, loginFailureLimit, loginFailureWindow, loginLockDuration, now)
			h.guard.fail(ipKey, loginIPFailureLimit, loginFailureWindow, loginLockDuration, now)
		}
		return err
	}
	h.guard.reset(accountKey)

	h.setRefreshCookie(w, session)
	httpapi.WriteJSON(w, http.StatusOK, loginResponse{
		AccessToken: session.AccessToken,
		User:        toPayload(session.User),
	})
	return nil
}

func (h *Handler) refresh(w http.ResponseWriter, r *http.Request) error {
	// 新旧版本曾用同名 cookie 但不同 Path 签发，浏览器可能带多个同名 cookie。
	// 全部收集起来逐个尝试，避免旧的残留 token 挡住新 token。
	session, err := h.svc.RefreshAny(r.Context(), cookieValues(r, h.cfg.RefreshCookie))
	if err != nil {
		// 刷新失败必须清掉坏 cookie，否则浏览器会一直带着它重试。
		h.clearRefreshCookie(w)
		return err
	}

	h.setRefreshCookie(w, session)
	httpapi.WriteJSON(w, http.StatusOK, loginResponse{
		AccessToken: session.AccessToken,
		User:        toPayload(session.User),
	})
	return nil
}

func (h *Handler) logout(w http.ResponseWriter, r *http.Request) error {
	// 同样收集所有同名 cookie 逐一作废，确保残留的旧 token 也被清理。
	for _, token := range cookieValues(r, h.cfg.RefreshCookie) {
		if err := h.svc.Logout(r.Context(), token); err != nil {
			return err
		}
	}
	h.clearRefreshCookie(w)
	httpapi.WriteNoContent(w)
	return nil
}

// cookieValues 返回请求里所有同名 cookie 的值（可能因不同 Path/Domain 而重复）。
// 使用 r.Cookies() 而非 r.Cookie()：后者在遇到同名时只返回一个，会漏掉其它。
func cookieValues(r *http.Request, name string) []string {
	values := make([]string, 0, 1)
	for _, c := range r.Cookies() {
		if c.Name == name && c.Value != "" {
			values = append(values, c.Value)
		}
	}
	return values
}

func (h *Handler) me(w http.ResponseWriter, r *http.Request) error {
	current, ok := httpapi.UserFrom(r.Context())
	if !ok {
		return apperr.Unauthorized("请先登录")
	}

	// 回库读一次：角色可能刚被管理员改过，不该继续用令牌里的旧值。
	fresh, err := h.svc.Me(r.Context(), current.ID)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"user": toPayload(fresh)})
	return nil
}

type passwordChangeRequest struct {
	OldPassword string `json:"oldPassword"`
	NewPassword string `json:"newPassword"`
}

func (h *Handler) changePassword(w http.ResponseWriter, r *http.Request) error {
	var req passwordChangeRequest
	if err := httpapi.DecodeJSON(r, &req); err != nil {
		return err
	}
	current, ok := httpapi.UserFrom(r.Context())
	if !ok {
		return apperr.Unauthorized("请先登录")
	}
	if err := h.svc.ChangeOwnPassword(r.Context(), current, req.OldPassword, req.NewPassword); err != nil {
		return err
	}
	// 旧会话已全部作废，顺手清掉浏览器里的 refresh cookie，避免下次刷新拿到坏凭据。
	h.clearRefreshCookie(w)
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "relogin": true})
	return nil
}

// setRefreshCookie 写 httpOnly cookie。
// 前端 JS 读不到它，这是 XSS 场景下 refresh token 不被直接偷走的唯一保障。
func (h *Handler) setRefreshCookie(w http.ResponseWriter, s *Session) {
	http.SetCookie(w, &http.Cookie{
		Name:     h.cfg.RefreshCookie,
		Value:    s.RefreshToken,
		Path:     "/",
		HttpOnly: true,
		Secure:   h.secure,
		SameSite: http.SameSiteLaxMode,
		Expires:  s.RefreshExpiresAt,
		MaxAge:   int(time.Until(s.RefreshExpiresAt).Seconds()),
	})
}

func (h *Handler) clearRefreshCookie(w http.ResponseWriter) {
	// 旧版后端曾用 Path=/api/auth 签发同名 cookie，只清 / 会漏掉它。
	// 同时清两个 Path，确保浏览器里不残留任何会挡住后续刷新的坏凭据。
	for _, path := range []string{"/", "/api", "/api/auth"} {
		http.SetCookie(w, &http.Cookie{
			Name:     h.cfg.RefreshCookie,
			Value:    "",
			Path:     path,
			HttpOnly: true,
			Secure:   h.secure,
			SameSite: http.SameSiteLaxMode,
			MaxAge:   -1,
			Expires:  time.Unix(0, 0),
		})
	}
}

// clientIP 取请求来源 IP。优先用 X-Forwarded-For 的第一跳——部署在可信反向代理
// 之后时这才是真实客户端；即使头部被伪造，账号维度的锁定仍然生效。
func clientIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		if first := strings.TrimSpace(strings.Split(xff, ",")[0]); first != "" {
			return first
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// isInvalidCredentials 只把「账号或口令错误」计入失败次数，
// 数据库故障之类的内部错误不应把用户锁在外面。
func isInvalidCredentials(err error) bool {
	var appErr *apperr.Error
	return errors.As(err, &appErr) && appErr.Code == apperr.CodeUnauthorized
}

func toPayload(u identity.User) userPayload {
	return userPayload{
		ID:       u.ID,
		Email:    u.Email,
		Name:     u.Name,
		Role:     string(u.Role),
		RoleName: u.Role.Label(),
	}
}
