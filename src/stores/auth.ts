import { defineStore } from 'pinia'
import { setAccessToken, refreshAuthSession, API_BASE } from '@/lib/api'
import { i18n } from '@/i18n'
import type { User } from '@/lib/types'

/**
 * 认证状态。
 *
 * access token 只存在内存：刷新页面后由 httpOnly 的 refresh cookie 换新的，
 * 这样 XSS 也偷不到长期令牌。
 */
export const useAuthStore = defineStore('auth', {
  state: () => ({
    user: null as User | null,
    ready: false,
  }),

  getters: {
    canWrite: (state) => state.user?.role === 'admin' || state.user?.role === 'operator',
    canApprove: (state) => state.user?.role === 'admin' || state.user?.role === 'approver',
    isAdmin: (state) => state.user?.role === 'admin',
  },

  actions: {
    /**
     * 页面启动时尝试用 refresh cookie 恢复会话。失败不抛错，交给路由守卫决定跳转。
     *
     * 复用 api.ts 的 refreshAuthSession（同一个单飞锁）：
     * 这样 bootstrap 和业务请求 401 触发的 refresh 不会并发两路
     * 抢用同一个 refresh token，避免触发后端重放检测被整段撤销会话。
     */
    async bootstrap() {
      if (this.ready) return
      try {
        const result = await refreshAuthSession()
        if (result.ok && result.user) {
          setAccessToken(result.accessToken ?? null)
          this.user = result.user as User
        } else {
          this.user = null
        }
      } catch {
        this.user = null
      } finally {
        this.ready = true
      }
    },

    async login(account: string, password: string) {
      const res = await fetch(`${API_BASE}/api/auth/login`, {
        method: 'POST',
        credentials: 'include',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ account, password }),
      })
      const data = await res.json().catch(() => null)
      if (!res.ok) {
        throw new Error(data?.error?.message ?? i18n.global.t('common.loginFailed'))
      }
      setAccessToken(data.accessToken)
      this.user = data.user
      this.ready = true
    },

    async logout() {
      try {
        await fetch(`${API_BASE}/api/auth/logout`, { method: 'POST', credentials: 'include' })
      } catch {
        // 登出失败不影响本地清理：用户点了退出就必须退出。
      }
      setAccessToken(null)
      this.user = null
    },
  },
})
