import { definePluginHost, errorMessage as hostErrorMessage, type ProxyTicketSource } from '@sub2api/host'
import { UUID_V4 } from './settings'

export const { setHost, useHost: useGrokBuildHost } = definePluginHost('grok_build')

const api = () => useGrokBuildHost().pluginApi

export function formatError(err: unknown, fallback: string): string {
  const host = useGrokBuildHost()
  if (host.i18n?.t) {
    const msg = hostErrorMessage(err, host.i18n.t)
    if (msg) return msg
  }
  if (err instanceof Error && err.message) return err.message
  return String(err || fallback)
}

export interface GrokCredentials {
  access_token?: string
  refresh_token?: string
  id_token?: string
  expires_at?: number
  email?: string
  user_id?: string
  principal_type?: string
  principal_id?: string
  team_id?: string
  agent_id?: string
  base_url?: string
  client_version?: string
  client_identifier?: string
  user_agent?: string
}

export interface OAuthStartResponse {
  session_id: string
  authorize_url: string
  redirect_uri: string
  expires_in: number
}

export interface DeviceStartResponse {
  session_id: string
  user_code: string
  verification_uri: string
  verification_uri_complete?: string
  interval: number
  expires_in: number
}

export interface DevicePollResponse {
  status: 'pending' | 'complete'
  interval?: number
  credentials?: GrokCredentials
}

export interface BillingProbeResponse {
  plan?: string
  usage_percent?: number
  monthly_limit_cents?: number
  used_cents?: number
  prepaid_balance?: number
  on_demand_cap?: number
  on_demand_used?: number
  period_type?: string
  period_start?: string
  period_end?: string
  weekly_status_code: number
  monthly_status_code: number
}

export interface IdentityOverrides {
  client_version?: string
  client_identifier?: string
  user_agent?: string
  agent_id?: string
}

async function ticketOf(source?: ProxyTicketSource): Promise<string | undefined> {
  if (!source) return undefined
  const t = await source()
  return t || undefined
}

function cleanOverrides(ov?: IdentityOverrides): Record<string, string> {
  if (!ov) return {}
  const out: Record<string, string> = {}
  for (const key of ['client_version', 'client_identifier', 'user_agent'] as const) {
    const val = ov[key]?.trim()
    if (val) out[key] = val
  }
  const agentId = ov.agent_id?.trim()
  if (agentId && UUID_V4.test(agentId)) {
    out.agent_id = agentId
  }
  return out
}

export async function startOAuth(team = false): Promise<OAuthStartResponse> {
  return api().post<OAuthStartResponse>('/auth/oauth/start', { team })
}

export async function exchangeOAuth(
  sessionId: string,
  callbackUrl: string,
  proxyTicket?: ProxyTicketSource,
  overrides?: IdentityOverrides
): Promise<{ credentials: GrokCredentials }> {
  return api().post<{ credentials: GrokCredentials }>('/auth/oauth/exchange', {
    ...cleanOverrides(overrides),
    session_id: sessionId,
    callback_url: callbackUrl.trim(),
    proxy_ticket: await ticketOf(proxyTicket),
  })
}

export async function startDevice(
  proxyTicket?: ProxyTicketSource,
  team = false,
  overrides?: IdentityOverrides
): Promise<DeviceStartResponse> {
  return api().post<DeviceStartResponse>('/auth/device/start', {
    ...cleanOverrides(overrides),
    team,
    proxy_ticket: await ticketOf(proxyTicket),
  })
}

export async function pollDevice(
  sessionId: string,
  proxyTicket?: ProxyTicketSource,
  overrides?: IdentityOverrides
): Promise<DevicePollResponse> {
  return api().post<DevicePollResponse>('/auth/device/poll', {
    ...cleanOverrides(overrides),
    session_id: sessionId,
    proxy_ticket: await ticketOf(proxyTicket),
  })
}

export async function convertSSO(
  ssoToken: string,
  proxyTicket?: ProxyTicketSource,
  overrides?: IdentityOverrides
): Promise<{ credentials: GrokCredentials }> {
  return api().post<{ credentials: GrokCredentials }>('/auth/sso/convert', {
    ...cleanOverrides(overrides),
    sso_token: ssoToken,
    proxy_ticket: await ticketOf(proxyTicket),
  })
}

export async function probeBilling(accountId: number): Promise<BillingProbeResponse> {
  return api().post<BillingProbeResponse>('/billing/probe', { account_id: accountId })
}
