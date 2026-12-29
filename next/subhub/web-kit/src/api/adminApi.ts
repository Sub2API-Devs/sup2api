import type { HubClient } from './createClient'
import { asList, asRecord, num, str, type RawRecord } from '../utils/parse'
import type { AdminUser, CreateApiKeyResult, LoginResponse, ManagementApiKey } from './types'

/** The management calls every Hub answers alike: sign-in and management API keys. */
export type AdminApi = ReturnType<typeof createAdminApi>

export function createAdminApi({ apiRequest }: Pick<HubClient, 'apiRequest'>) {
  async function adminLogin(username: string, password: string): Promise<LoginResponse> {
    return apiRequest<LoginResponse>('/api/v1/admin/login', {
      method: 'POST',
      body: { username, password },
      skipAuthRedirect: true
    })
  }

  async function adminLogout(): Promise<void> {
    await apiRequest('/api/v1/admin/logout', { method: 'POST', silent: true, skipAuthRedirect: true })
  }

  async function fetchAdminMe(): Promise<AdminUser> {
    const raw = asRecord(await apiRequest<unknown>('/api/v1/admin/me', { silent: true }))
    const u = asRecord(raw.user ?? raw)
    return { id: num(u.id), username: str(u.username, 'admin'), role: str(u.role, 'admin') }
  }

  async function fetchManagementApiKeys(silent = false): Promise<ManagementApiKey[]> {
    const raw = await apiRequest<unknown>('/api/v1/api-keys', { silent })
    const { items, api_keys: apiKeys } = asRecord(raw)
    return asList([raw, items, apiKeys].find(Array.isArray)).map((item) => {
      const r = asRecord(item)
      return {
        id: num(r.id),
        name: str(r.name).trim(),
        kind: str(r.kind, 'admin'),
        key_prefix: str(r.key_prefix),
        api_key: str(r.api_key || r.key),
        status: str(r.status, 'active'),
        last_used_at: typeof r.last_used_at === 'string' ? r.last_used_at : null,
        created_at: str(r.created_at)
      }
    })
  }

  async function createManagementApiKey(name: string): Promise<CreateApiKeyResult> {
    const r = await apiRequest<RawRecord>('/api/v1/api-keys', {
      method: 'POST',
      body: { name }
    })
    const inner = asRecord(r.api_key_record ?? r)
    return {
      id: num(inner.id ?? r.id),
      name: str(inner.name ?? r.name, name),
      key_prefix: str(inner.key_prefix ?? r.key_prefix),
      api_key: str(r.api_key ?? r.key ?? r.secret ?? inner.api_key),
      created_at: str(inner.created_at ?? r.created_at)
    }
  }

  async function deleteManagementApiKey(id: number): Promise<void> {
    await apiRequest(`/api/v1/api-keys/${id}`, { method: 'DELETE' })
  }

  return {
    adminLogin,
    adminLogout,
    fetchAdminMe,
    fetchManagementApiKeys,
    createManagementApiKey,
    deleteManagementApiKey
  }
}
