import type { LText, RateLimited } from './common'

// ------------------------------------------------------------------ auth / me

export interface TokenResponse {
  /** A session token (s2s_, CONTRACTS §100); the server renews it while used. */
  access_token: string
  /** The session's idle timeout, seconds (a second step's flow lifetime). */
  expires_in: number
  user?: Me
  /** A correct password on an account with two-factor: POST /auth/login/2fa finishes the login. */
  two_factor_required?: boolean
  flow_token?: string
}

/** The caller; its account's rate caps are read-only here, an administrator sets them. */
export interface Me extends RateLimited {
  id: number
  email: string
  display_name: string
  roles: string[]
  permissions: string[]
  superuser: boolean
  /** authz version the permissions were read at (CONTRACTS §5.2). */
  authz_version?: number
}

export interface MenuItem {
  id: string
  label: LText
  icon?: string
  path: string
  plugin_key?: string
}

export interface MenuSection {
  section: string | Record<string, string>
  label?: string | Record<string, string>
  items: MenuItem[]
}
