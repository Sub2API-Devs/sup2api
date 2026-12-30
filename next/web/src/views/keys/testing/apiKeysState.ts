// State behind testing/apiKeysView.ts: what the mocked modules answer with.
// Kept apart because the vi.mock factories import it before the view exists.
import { vi } from 'vitest'
import type { ApiKey } from '@/api/types'

export const mocks = {
  get: vi.fn(),
  list: vi.fn(),
  post: vi.fn(),
  patch: vi.fn(),
  del: vi.fn(),
  confirm: vi.fn(),
  toast: vi.fn(),
  notifyError: vi.fn(),
  copyText: vi.fn(),
  permissions: new Set<string>()
}

export const GROUPS = [
  { id: 1, name: 'default', rate_multiplier: '1', platforms: ['anthropic'], model_allowlist: [] },
  { id: 2, name: 'vip', rate_multiplier: '0.8', effective_rate: '0.72', exclusive: true, platforms: ['anthropic', 'openai'], served_protocols: [{ protocol: 'anthropic.messages' }, { protocol: 'openai.chat' }], model_allowlist: ['claude-sonnet-4-5'] }
]
export const key = (k: Partial<ApiKey> = {}): ApiKey => ({
  id: 7,
  name: 'laptop',
  group_id: 1,
  group_name: 'default',
  group_status: 'active',
  platforms: ['anthropic'],
  key_prefix: 'sk-s2a-lap07',
  copyable: true,
  status: 'active',
  created_at: '2026-10-01T00:00:00Z',
  last_used_at: null,
  expires_at: null,
  allowed_ips: ['192.0.2.0/24'],
  quota_limit: '10',
  quota_used: '4',
  rpm_limit: 60,
  live: { rpm: 12, tpm: 300, concurrency: 1 },
  ...k
})
export const runner = () =>
  key({
    id: 8,
    name: 'ci-runner',
    key_prefix: 'sk-s2a-run08',
    group_id: 2,
    group_name: 'vip',
    platforms: ['anthropic', 'openai'],
    allowed_ips: []
  })
export const legacy = () => key({ id: 9, name: 'old-script', key_prefix: 'sk-s2a-old09', copyable: false })

export type ListQuery = Record<string, unknown> & { page: number; page_size: number }
/** The keys the server holds; `matching` narrows what a filtered request gets. */
export const server = {
  stored: [] as ApiKey[],
  matching: (() => true) as (k: ApiKey, query: Record<string, unknown>) => boolean
}
/** Changes a stored key and answers with it, as PATCH does. */
export function patched(path: string, body: Partial<ApiKey>) {
  const k = server.stored.find(x => path.endsWith(`/${x.id}`))!
  return { ...Object.assign(k, body) }
}
export const listQueries = () => mocks.list.mock.calls.map(([, query]) => query as ListQuery)
export const lastListQuery = () => listQueries().at(-1)!
/** The requests of the usage summaries of all keys (today, last 30 days). */
export const summaryCalls = () => mocks.get.mock.calls.filter(([path, q]) => path === '/me/usage/summary' && q.group_by === 'api_key')
