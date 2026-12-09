// Fixtures of the protocols page specs: protocols as GET /protocols lists
// them. chat is the core's with a plugin candidate, acmeChat a plugin's.
import type { ConverterCandidate, ProtocolInfo } from '@/api/types'

export const CODEC = '_acme__codec'

export const candidate = (provider: string, over: Partial<ConverterCandidate> = {}): ConverterCandidate => ({
  provider,
  version: '1.2.0',
  state: 'inactive',
  reason: 'owner_kept',
  can_activate: true,
  ...over
})

/** A protocol the core owns and converts both ways, opened by no account. */
export function protocol(id: string, over: Partial<ProtocolInfo> = {}): ProtocolInfo {
  const owner = over.owner ?? 'core'
  return {
    protocol: id,
    label: { en: id, zh: id },
    platform: id.split('.')[0],
    owner,
    domain: 'chat',
    inbound: { active: { provider: owner, version: '', state: 'owner' }, candidates: [], choice: { provider: owner, chosen_by: null, chosen_at: null } },
    outbound: { active: { provider: owner, version: '', state: 'owner' }, candidates: [], replaceable: false },
    accounts: { extra: 0, model_rule: 0, stale: 0 },
    health: { failures_1h: 0, p99_ms: 0 },
    warnings: [],
    ...over
  }
}

/** The core's chat protocol, which the codec plugin also converts (kept out at install). */
export const chat = () => protocol('openai.chat', { inbound: { active: { provider: 'core', version: '', state: 'owner' }, candidates: [candidate(CODEC)], choice: { provider: 'core', chosen_by: null, chosen_at: null } } })

/** The same protocol once an administrator handed its inbound side to the codec plugin. */
export const chatReplaced = () =>
  protocol('openai.chat', {
    inbound: {
      active: { provider: CODEC, version: '1.2.0', state: 'replaced' },
      candidates: [candidate('core', { version: '', reason: 'not_chosen' })],
      choice: { provider: CODEC, chosen_by: 'admin@example.com', chosen_at: '2026-12-01T06:02:00Z' }
    },
    health: { failures_1h: 8, p99_ms: 0.4 }
  })

/** A plugin's own protocol, which another plugin converts too. */
export const acmeChat = () =>
  protocol('acme.chat', {
    owner: 'acme',
    inbound: { active: { provider: 'acme', version: '2.0.0', state: 'owner' }, candidates: [candidate(CODEC)], choice: { provider: 'acme', chosen_by: null, chosen_at: null } },
    outbound: { active: null, candidates: [], replaceable: false }
  })
