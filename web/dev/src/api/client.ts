import type { LoginResult, Me } from './types'

// The access token lives in an HttpOnly cookie the server sets: this code
// never sees it. CLIENT_HEADER asks for the cookie at sign-in and makes the
// server read it afterwards. The cached profile (no secret) marks a signed-in
// browser for the route guards. A server with AUTH_COOKIE_SESSIONS=false
// returns the token instead, which is then kept in localStorage.
const CLIENT_HEADER = 'X-Session-Client'
const CLIENT_NAME = 'dashboard'
const TOKEN_KEY = 'ims.dev.bearer'
const ME_KEY = 'ims.dev.me'

/** RFC 9457 problem body as rendered by the API. */
export interface Problem {
  title?: string
  detail?: string
  status?: number
  error_code?: string
  errors?: Record<string, string[]>
  meta?: Record<string, unknown>
  retry_after?: number
  trace_id?: string
}

export class ApiError extends Error {
  status: number
  code?: string
  /** Field errors from a 422 (dot-path field -> messages). */
  errors?: Record<string, string[]>
  /** Extension data, e.g. {feature_key, limit, current} on a 402. */
  meta?: Record<string, unknown>
  /** Seconds to wait before retrying a 429. */
  retryAfter?: number
  traceId?: string

  constructor(message: string, status: number, problem?: Problem | null) {
    super(message)
    this.name = 'ApiError'
    this.status = status
    this.code = problem?.error_code
    this.errors = problem?.errors
    this.meta = problem?.meta
    this.retryAfter = problem?.retry_after
    this.traceId = problem?.trace_id
  }
}

function problemError(status: number, payload: unknown): ApiError {
  const problem = payload && typeof payload === 'object' ? (payload as Problem) : null
  const detail = problem?.detail ?? problem?.title ?? `Request failed (${status})`
  return new ApiError(detail, status, problem)
}

// The token used to be kept under this key; nothing reads it any more.
try {
  localStorage.removeItem('ims.dev.token')
} catch {
  /* storage disabled */
}

function getToken(): string | null {
  try {
    return localStorage.getItem(TOKEN_KEY)
  } catch {
    return null
  }
}

export function setToken(token: string | null): void {
  try {
    if (token) localStorage.setItem(TOKEN_KEY, token)
    else localStorage.removeItem(TOKEN_KEY)
  } catch {
    /* storage disabled */
  }
}

export function getCachedMe(): Me | null {
  try {
    const raw = localStorage.getItem(ME_KEY)
    return raw ? (JSON.parse(raw) as Me) : null
  } catch {
    return memoryMe
  }
}

export function setCachedMe(me: Me | null): void {
  memoryMe = me
  try {
    if (me) localStorage.setItem(ME_KEY, JSON.stringify(me))
    else localStorage.removeItem(ME_KEY)
  } catch {
    /* storage disabled */
  }
}

let memoryMe: Me | null = null

export function isSignedIn(): boolean {
  return getCachedMe() !== null
}

// Every tab shares the cookie, so a sign-in or sign-out in one changes who the
// others are: they reload.
const channel = typeof BroadcastChannel === 'undefined' ? null : new BroadcastChannel('ims.dev.session')
channel?.addEventListener('message', () => window.location.reload())

export function announceSessionChange(): void {
  channel?.postMessage('changed')
}

/** The headers every request carries. */
function sessionHeaders(json = false): Headers {
  const headers = new Headers({ [CLIENT_HEADER]: CLIENT_NAME })
  if (json) headers.set('Content-Type', 'application/json')
  const token = getToken()
  if (token) headers.set('Authorization', `Bearer ${token}`)
  return headers
}

export function clearSession(): void {
  const had = isSignedIn()
  setToken(null)
  setCachedMe(null)
  // Only on a change, so tabs cannot keep reloading each other.
  if (had) announceSessionChange()
}

/** Revokes the session on the server and clears the cookie (best effort). */
export async function revokeSession(): Promise<void> {
  try {
    await fetch('/api/v1/logout', {
      method: 'POST',
      headers: sessionHeaders(true),
      body: JSON.stringify({ device: 'dev-dashboard' }),
    })
  } catch {
    /* offline: the local session is still cleared */
  }
  setToken(null)
}

/** Signs out: revokes the session on the server, then clears it here. */
export async function logoutRedirect(): Promise<void> {
  await revokeSession()
  clearSession()
  window.location.assign('/dev/login')
}

type QueryValue = string | number | boolean | undefined | null

interface RequestOptions {
  method?: 'GET' | 'POST' | 'PATCH' | 'PUT' | 'DELETE'
  body?: unknown
  query?: Record<string, QueryValue>
  signal?: AbortSignal
  /** Keep the raw {data, links, meta} envelope (cursor lists). */
  unwrap?: boolean
}

export async function api<T>(path: string, options: RequestOptions = {}): Promise<T> {
  const url = new URL(path, window.location.origin)
  if (options.query) {
    for (const [key, value] of Object.entries(options.query)) {
      if (value === undefined || value === null || value === '') continue
      url.searchParams.set(key, String(value))
    }
  }
  const headers = sessionHeaders(options.body !== undefined)

  const response = await fetch(url.toString(), {
    method: options.method ?? 'GET',
    headers,
    body: options.body === undefined ? undefined : JSON.stringify(options.body),
    signal: options.signal,
  })

  const isJSON = response.headers.get('content-type')?.includes('json') ?? false
  const payload = isJSON ? await response.json().catch(() => null) : null

  if (!response.ok) {
    if (response.status === 401) {
      clearSession()
      if (!window.location.pathname.endsWith('/login')) window.location.assign('/dev/login')
    }
    throw problemError(response.status, payload)
  }

  if (payload && typeof payload === 'object' && 'data' in payload) {
    if (options.unwrap === false) return payload as T
    return (payload as { data: T }).data
  }
  return payload as T
}

export async function apiBlob(path: string, signal?: AbortSignal): Promise<Blob> {
  const response = await fetch(new URL(path, window.location.origin).toString(), {
    headers: sessionHeaders(),
    signal,
  })
  if (!response.ok) {
    if (response.status === 401) {
      clearSession()
      if (!window.location.pathname.endsWith('/login')) window.location.assign('/dev/login')
    }
    const payload = await response.json().catch(() => null)
    throw problemError(response.status, payload)
  }
  return response.blob()
}

export async function login(email: string, password: string): Promise<LoginResult> {
  const response = await fetch('/api/v1/login', {
    method: 'POST',
    headers: sessionHeaders(true),
    body: JSON.stringify({ email, password, device: 'dev-dashboard' }),
  })
  const payload = await response.json().catch(() => null)
  if (!response.ok) {
    throw problemError(response.status, payload)
  }
  return (payload as { data: LoginResult }).data
}

/** Completes an OTP_REQUIRED sign-in with a code (or a recovery code). */
export async function verifyOTP(email: string, otp: string): Promise<LoginResult> {
  const response = await fetch('/api/v1/verify-otp', {
    method: 'POST',
    headers: sessionHeaders(true),
    body: JSON.stringify({ email, otp, device: 'dev-dashboard' }),
  })
  const payload = await response.json().catch(() => null)
  if (!response.ok) {
    throw problemError(response.status, payload)
  }
  return (payload as { data: LoginResult }).data
}

export function fetchMe(): Promise<Me> {
  return api<Me>('/dev/api/me')
}

/**
 * Writes sample logs/exceptions (POST /dev/api/simulate-events) and waits
 * for the telemetry collector's batch flush (750 ms), so a refetch right
 * after sees them.
 */
export async function writeSampleEvents(body: { logs: number; level: 'warn' | 'error'; exception: boolean }): Promise<void> {
  await api('/dev/api/simulate-events', { method: 'POST', body })
  await new Promise((resolve) => setTimeout(resolve, 1000))
}
