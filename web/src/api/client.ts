import type { components } from './schema'

export type ErrorCode = components['schemas']['ErrorBody']['error']['code'] | 'network'

/** ApiError carries the server's error envelope (or a network failure). */
export class ApiError extends Error {
  readonly status: number
  readonly code: ErrorCode
  readonly fields: Record<string, string>
  readonly requestId: string | undefined
  readonly retryAfter: number | undefined

  constructor(
    status: number,
    code: ErrorCode,
    message: string,
    fields: Record<string, string> = {},
    requestId?: string,
    retryAfter?: number,
  ) {
    super(message)
    this.status = status
    this.code = code
    this.fields = fields
    this.requestId = requestId
    this.retryAfter = retryAfter
  }
}

let csrfToken: string | null = null
const unauthListeners = new Set<() => void>()

export function setCsrfToken(token: string | null) {
  csrfToken = token
}

/** onUnauthenticated registers a callback for any 401 from an authenticated call. */
export function onUnauthenticated(fn: () => void): () => void {
  unauthListeners.add(fn)
  return () => unauthListeners.delete(fn)
}

type Method = 'GET' | 'POST' | 'PATCH' | 'DELETE'

export async function request<T>(method: Method, path: string, body?: unknown, signal?: AbortSignal): Promise<T> {
  const headers: Record<string, string> = { Accept: 'application/json' }
  if (body !== undefined) headers['Content-Type'] = 'application/json'
  if (method !== 'GET' && csrfToken) headers['X-CSRF-Token'] = csrfToken
  let res: Response
  try {
    res = await fetch(path, {
      method,
      headers,
      body: body === undefined ? undefined : JSON.stringify(body),
      credentials: 'same-origin',
      signal,
    })
  } catch (err) {
    if (err instanceof DOMException && err.name === 'AbortError') throw err
    throw new ApiError(0, 'network', 'Cannot reach the Sentinel API. Check your connection and try again.')
  }
  if (res.status === 204) return undefined as T
  const text = await res.text()
  let data: unknown = undefined
  if (text) {
    try {
      data = JSON.parse(text)
    } catch {
      data = undefined
    }
  }
  if (!res.ok) {
    const env = (
      data as { error?: { code?: ErrorCode; message?: string; fields?: Record<string, string>; request_id?: string } }
    )?.error
    const retry = Number(res.headers.get('Retry-After') ?? '') || undefined
    const error = new ApiError(
      res.status,
      env?.code ?? 'internal',
      env?.message ?? `Request failed (${res.status}).`,
      env?.fields ?? {},
      env?.request_id,
      retry,
    )
    // The session probe and login handle their own 401s. Letting them fire the
    // listeners would clear the query cache and cancel in-flight public
    // requests, leaving the anonymous status page stuck on its skeleton.
    if (res.status === 401 && !path.startsWith('/api/auth/')) unauthListeners.forEach((fn) => fn())
    throw error
  }
  return data as T
}

export const api = {
  get: <T>(path: string, signal?: AbortSignal) => request<T>('GET', path, undefined, signal),
  post: <T>(path: string, body?: unknown) => request<T>('POST', path, body ?? {}),
  patch: <T>(path: string, body: unknown) => request<T>('PATCH', path, body),
  del: <T = void>(path: string) => request<T>('DELETE', path),
}

/** qs builds a query string, skipping empty values. */
export function qs(params: Record<string, string | number | boolean | null | undefined>): string {
  const sp = new URLSearchParams()
  for (const [k, v] of Object.entries(params)) {
    if (v === undefined || v === null || v === '') continue
    sp.set(k, String(v))
  }
  const s = sp.toString()
  return s ? `?${s}` : ''
}
