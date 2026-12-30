import { normalizeAccount } from '@/api/hub'
import type { GrokAccount } from '@/api/types'

export const makeAccount = (fields: Partial<GrokAccount> = {}): GrokAccount =>
  normalizeAccount({ id: 7, name: 'grok-07', email: 'user7@example.com', auth_type: 'grok_oauth', status: 'active', ...fields })
