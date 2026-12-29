import { normalizeAccount } from '@/api/hub'
import type { GptAccount } from '@/api/types'

export const makeAccount = (fields: Partial<GptAccount> = {}): GptAccount =>
  normalizeAccount({ id: 7, name: 'us-pro-07', email: 'user7@example.com', status: 'active', ...fields })
