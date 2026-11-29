import { useQuery } from '@tanstack/react-query'
import {
  announceSessionChange,
  api,
  clearSessionState,
  getActing,
  getSessionMarker,
  getToken,
  setActing,
  setSessionMarker,
  setToken,
  type Acting,
  type LoginResult,
  type User,
} from '../api/client'
import { queryClient } from '../query'

// The signed-in session: who the user is and what they may do. The token is in
// an HttpOnly cookie (api/client); the profile and permissions are cached by
// TanStack Query.

export interface Permission {
  id: number
  name: string
}

export interface Session {
  user: User
  permissions: Set<string>
  /** Super-Admins pass every permission check. */
  superAdmin: boolean
  /** The account has no organization (staff), and nobody is acting as a user. */
  isPlatformUser: boolean
  /** Staff impersonating an organization or logged in as a user. */
  acting: Acting | null
}

const DEVICE = deviceName()

function deviceName(): string {
  if (typeof navigator === 'undefined') return 'Web'
  const ua = navigator.userAgent
  const browser = /Edg\//.test(ua) ? 'Edge' : /Firefox\//.test(ua) ? 'Firefox' : /Chrome\//.test(ua) ? 'Chrome' : /Safari\//.test(ua) ? 'Safari' : 'Browser'
  const os = /Windows/.test(ua) ? 'Windows' : /Mac OS X/.test(ua) ? 'macOS' : /Android/.test(ua) ? 'Android' : /iPhone|iPad/.test(ua) ? 'iOS' : /Linux/.test(ua) ? 'Linux' : ''
  return `Web · ${browser}${os ? ` on ${os}` : ''}`
}

/** A sign-in that still needs a second factor. */
export interface PendingSecondFactor {
  email: string
  method: 'totp' | 'email'
  remember: boolean
}

/** A sign-in whose session only reaches the two-factor setup routes. */
export interface SetupOnlySession {
  /** Only when the server answers with bearer tokens. */
  token?: string
  remember: boolean
}

export type SignInOutcome =
  | { kind: 'signed-in' }
  | { kind: 'second-factor'; pending: PendingSecondFactor }
  | { kind: 'two-factor-setup'; setup: SetupOnlySession }

let setupOnly: SetupOnlySession | null = null

/** The setup-only session, also after a reload of the setup page. */
export function getSetupOnlySession(): SetupOnlySession | null {
  if (setupOnly) return setupOnly
  const marker = getSessionMarker()
  if (marker === 'setup' || marker === 'setup-remember') return { remember: marker === 'setup-remember' }
  return null
}

/** The server said this session must turn on two-factor first. */
export function requireTwoFactorSetup(): void {
  if (!getSetupOnlySession()) setSessionMarker('setup')
}

/**
 * The session is signed in. `token` is null for a cookie session (the cookie
 * is already set); a server without cookie sessions sends it.
 */
export function startSession(token: string | null | undefined, remember: boolean): void {
  setupOnly = null
  setActing(null)
  if (token) setToken(token, remember)
  setSessionMarker('full')
  queryClient.clear()
  announceSessionChange()
}

function finish(result: LoginResult, email: string, remember: boolean): SignInOutcome {
  if (result.status === 'OTP_REQUIRED') {
    return { kind: 'second-factor', pending: { email, method: result.method ?? 'totp', remember } }
  }
  if (result.status === 'TWO_FACTOR_SETUP_REQUIRED') {
    clearSessionState()
    setupOnly = { token: result.token ?? undefined, remember }
    setSessionMarker(remember ? 'setup-remember' : 'setup')
    announceSessionChange()
    return { kind: 'two-factor-setup', setup: setupOnly }
  }
  startSession(result.token, remember)
  return { kind: 'signed-in' }
}

export async function signIn(email: string, password: string, remember: boolean): Promise<SignInOutcome> {
  const result = await api<LoginResult>('/login', {
    method: 'POST',
    body: { email, password, device: DEVICE, remember },
    quiet: true,
    anonymous: true,
  })
  return finish(result, email, remember)
}

export async function verifySecondFactor(pending: PendingSecondFactor, code: string): Promise<SignInOutcome> {
  const result = await api<LoginResult>('/verify-otp', {
    method: 'POST',
    body: { email: pending.email, otp: code.trim(), device: DEVICE, remember: pending.remember },
    quiet: true,
    anonymous: true,
  })
  return finish(result, pending.email, pending.remember)
}

/** Revokes the session on the server (best effort) and clears everything local. */
export async function signOut(): Promise<void> {
  if (getSessionMarker() || getToken()) {
    try {
      // The server revokes the token and clears the cookie.
      await api('/logout', { method: 'POST', body: { device: DEVICE }, quiet: true, token: setupOnly?.token })
    } catch {
      /* offline or already revoked: the local session is cleared anyway */
    }
  }
  forgetSession()
}

let sessionEnded = false

/**
 * Clears the local session without calling the server. `ended` marks it as
 * ended by the server (a 401), so the sign-in page can say so once.
 */
export function forgetSession(ended = false): void {
  const had = getSessionMarker() !== null
  setupOnly = null
  clearSessionState()
  queryClient.clear()
  if (ended) sessionEnded = true
  // Only on a change, so tabs cannot keep reloading each other.
  if (had) announceSessionChange()
}

/** True once after the server ended the session; resets when read. */
export function takeSessionEndedNotice(): boolean {
  const value = sessionEnded
  sessionEnded = false
  return value
}

export function isSignedIn(): boolean {
  return getSessionMarker() === 'full'
}

interface ProfilePermissions {
  super_admin: boolean
  permissions: string[]
  acting_as: boolean
}

// Both calls carry the acting headers, so logging in as a user loads that
// user's profile and permissions and the app renders as they see it.
async function loadSession(): Promise<Session> {
  const [user, granted] = await Promise.all([
    api<User>('/user/profile'),
    api<ProfilePermissions>('/user/profile/permissions').catch(() => ({ super_admin: false, permissions: [], acting_as: false })),
  ])
  return {
    user,
    permissions: new Set(granted.permissions),
    superAdmin: granted.super_admin,
    isPlatformUser: user.tenant_id == null,
    acting: getActing(),
  }
}

/** Starts impersonating an organization or logging in as a user, or stops (null). */
export async function changeActing(acting: Acting | null): Promise<void> {
  setActing(acting)
  // Everything cached belongs to whoever the app was acting as before.
  queryClient.clear()
  await queryClient.fetchQuery(sessionQuery)
}

export const sessionQuery = {
  queryKey: ['session'] as const,
  queryFn: loadSession,
  staleTime: 60_000,
}

/** The current session; only use inside the signed-in area. */
export function useSession(): Session | undefined {
  return useQuery(sessionQuery).data
}

/**
 * Where the signed-in account saves its own profile: platform staff (no
 * organization) use the internal routes, organization members their own.
 */
export function ownProfile(session: Session | undefined): { update: { path: string; method: 'PATCH' | 'POST' }; avatar: string } {
  return session?.isPlatformUser
    ? { update: { path: '/internal/user/profile/update', method: 'PATCH' }, avatar: '/internal/user/profile/update-avatar' }
    : { update: { path: '/user/profile/update', method: 'POST' }, avatar: '/user/profile/update-avatar' }
}

/** Whether the session holds a permission (UI hint only; the API enforces). */
export function can(session: Session | undefined, permission: string): boolean {
  return Boolean(session && (session.superAdmin || session.permissions.has(permission)))
}
