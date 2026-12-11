/**
 * 统一的取数层。
 *
 * 三件事必须在这里做掉，否则每个页面都要重复一遍：
 *   1. 带上 access token（只放在内存，刷新页面靠 refresh cookie 续期）
 *   2. 401 时用 refresh token 单飞换新令牌并重试一次
 *   3. 把后端 {"error":{code,message}} 统一抛成 RequestError，页面只需要 catch 后弹提示
 */

import { i18n } from '@/i18n'

export interface ApiErrorBody {
  code: string
  message: string
  details?: unknown
  requestId?: string
}

export class RequestError extends Error {
  readonly status: number
  readonly code: string
  readonly details?: unknown

  constructor(status: number, body: ApiErrorBody) {
    super(body.message || i18n.global.t('common.requestFailed'))
    this.name = 'RequestError'
    this.status = status
    this.code = body.code || 'UNKNOWN'
    this.details = body.details
  }
}

let accessToken: string | null = null

export function setAccessToken(token: string | null) {
  accessToken = token
}

export function hasAccessToken() {
  return Boolean(accessToken)
}

export const API_BASE = import.meta.env.VITE_API_BASE ?? ''

type Options = {
  method?: string
  body?: unknown
  /** 内部使用：标记这次请求已经重试过，避免刷新失败时无限递归 */
  retried?: boolean
}

let refreshing: Promise<RefreshResult> | null = null

export interface RefreshResult {
  ok: boolean
  accessToken?: string
  user?: { id: string; email: string; name: string; role: string }
}

/**
 * 单飞刷新：并发 N 个请求同时 401 时，只发一次 refresh。
 * 这里刻意「不」与 auth store 的 bootstrap 各自为战——
 * 所有需要换 token 的地方都走这一个入口，避免两个 refresh 请求
 * 用同一个 cookie 里的 refresh token 并发打出去，触发后端的
 * 「重放检测 → 撤销全部会话」，把用户踢回登录页。
 */
async function refreshSession(): Promise<RefreshResult> {
  if (refreshing) return refreshing

  refreshing = (async (): Promise<RefreshResult> => {
    try {
      const res = await fetch(`${API_BASE}/api/auth/refresh`, {
        method: 'POST',
        credentials: 'include',
      })
      if (!res.ok) return { ok: false }
      const data = await res.json()
      accessToken = data.accessToken ?? null
      return {
        ok: Boolean(accessToken),
        accessToken: data.accessToken ?? undefined,
        user: data.user ?? undefined,
      }
    } catch {
      return { ok: false }
    } finally {
      refreshing = null
    }
  })()

  return refreshing
}

/** 导出供 auth store 复用同一个单飞 refresh，避免并发竞态。 */
export async function refreshAuthSession(): Promise<RefreshResult> {
  return refreshSession()
}

export async function request<T>(path: string, options: Options = {}): Promise<T> {
  const { method = 'GET', body, retried = false } = options

  const headers: Record<string, string> = {}
  if (body !== undefined) headers['Content-Type'] = 'application/json'
  if (accessToken) headers.Authorization = `Bearer ${accessToken}`

  const res = await fetch(`${API_BASE}${path}`, {
    method,
    headers,
    credentials: 'include',
    body: body === undefined ? undefined : JSON.stringify(body),
  })

  if (res.status === 401 && !retried) {
    const refreshed = await refreshSession()
    if (refreshed.ok) {
      return request<T>(path, { ...options, retried: true })
    }
  }

  const text = await res.text()
  const payload = text ? safeParse(text) : null

  if (!res.ok) {
    const err = (payload as { error?: ApiErrorBody } | null)?.error
    throw new RequestError(res.status, err ?? { code: 'UNKNOWN', message: i18n.global.t('common.requestFailedHttp', { status: res.status }) })
  }

  return payload as T
}

function safeParse(text: string): unknown {
  try {
    return JSON.parse(text)
  } catch {
    return null
  }
}

/**
 * 带鉴权下载文件并触发浏览器保存。
 *
 * 不能直接用 <a href> 指向下载接口：接口需要 Authorization 头，
 * 而令牌不能进 URL（会落到浏览器历史、Nginx 访问日志和 Referer）。
 * 这里用 fetch 取 blob，401 时与普通请求一样先刷新会话再重试一次。
 */
export async function downloadFile(path: string, filename: string, retried = false): Promise<void> {
  const headers: Record<string, string> = {}
  if (accessToken) headers.Authorization = `Bearer ${accessToken}`

  const res = await fetch(`${API_BASE}${path}`, { headers, credentials: 'include' })

  if (res.status === 401 && !retried) {
    const refreshed = await refreshSession()
    if (refreshed.ok) {
      return downloadFile(path, filename, true)
    }
  }

  if (!res.ok) {
    const text = await res.text()
    const payload = text ? safeParse(text) : null
    const err = (payload as { error?: ApiErrorBody } | null)?.error
    throw new RequestError(
      res.status,
      err ?? { code: 'DOWNLOAD_FAILED', message: i18n.global.t('common.requestFailedHttp', { status: res.status }) },
    )
  }

  const blob = await res.blob()
  const objectURL = URL.createObjectURL(blob)
  const link = document.createElement('a')
  link.href = objectURL
  link.download = filename
  document.body.appendChild(link)
  link.click()
  link.remove()
  URL.revokeObjectURL(objectURL)
}

// ── SSE ─────────────────────────────────────────────────────

export interface StreamEvent {
  /** 服务端事件序号，用于断线重连时回放 */
  id?: number
  data: Record<string, unknown>
}

/**
 * 读取 SSE 流。
 *
 * 不用 EventSource：它无法设置 Authorization 头，令牌就只能进 URL，
 * 而 URL 会进浏览器历史、Nginx access log 和 Referer。
 *
 * onEvent 返回 false 表示可以主动结束（例如收到终态事件）。
 */
export async function openStream(
  path: string,
  onEvent: (event: StreamEvent) => void | boolean,
  options: { signal?: AbortSignal; lastEventId?: number } = {},
): Promise<void> {
  const headers: Record<string, string> = { Accept: 'text/event-stream' }
  if (accessToken) headers.Authorization = `Bearer ${accessToken}`
  if (options.lastEventId) headers['Last-Event-ID'] = String(options.lastEventId)

  const res = await fetch(`${API_BASE}${path}`, { headers, credentials: 'include', signal: options.signal })
  if (!res.ok || !res.body) {
    throw new RequestError(res.status, { code: 'STREAM_FAILED', message: i18n.global.t('common.streamFailed', { status: res.status }) })
  }

  const reader = res.body.getReader()
  const decoder = new TextDecoder()
  let buffer = ''

  while (true) {
    const { value, done } = await reader.read()
    if (done) break
    buffer += decoder.decode(value, { stream: true })

    // SSE 以空行分隔事件块；\r\n 也要兼容（部分代理会改写换行）。
    let boundary = buffer.indexOf('\n\n')
    let boundaryLen = 2
    if (boundary === -1) {
      boundary = buffer.indexOf('\r\n\r\n')
      boundaryLen = 4
    }
    while (boundary !== -1) {
      const chunk = buffer.slice(0, boundary)
      buffer = buffer.slice(boundary + boundaryLen)

      const event = parseChunk(chunk)
      if (event) {
        const keepGoing = onEvent(event)
        if (keepGoing === false) {
          await reader.cancel()
          return
        }
      }

      boundary = buffer.indexOf('\n\n')
      boundaryLen = 2
      if (boundary === -1) {
        boundary = buffer.indexOf('\r\n\r\n')
        boundaryLen = 4
      }
    }
  }
}

function parseChunk(chunk: string): StreamEvent | null {
  let id: number | undefined
  const dataLines: string[] = []

  for (const rawLine of chunk.split('\n')) {
    const line = rawLine.replace(/\r$/, '')
    if (line.startsWith(':')) continue // 心跳注释
    if (line.startsWith('id: ')) {
      const parsed = Number(line.slice(4))
      if (!Number.isNaN(parsed)) id = parsed
      continue
    }
    if (line.startsWith('data: ')) dataLines.push(line.slice(6))
  }

  if (dataLines.length === 0) return null
  try {
    return { id, data: JSON.parse(dataLines.join('\n')) }
  } catch {
    return null
  }
}
