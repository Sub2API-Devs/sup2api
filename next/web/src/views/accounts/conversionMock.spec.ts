// @vitest-environment node
// The conversion model in the dev mock answers what the control plane is
// designed to: the declared, suggested and selectable protocols of an account
// type, an account's extra_protocols with their field errors, the protocols
// page and the switch of a protocol's inbound converter.
import { beforeAll, describe, expect, it } from 'vitest'
import type { Account, AccountServedProtocol, AccountType, ProtocolAccount, ProtocolEvent, ProtocolInfo, ProtocolMatrix } from '@/api/types'
import { mockServer, type MockServer } from '@/testing/mockServer'

const CODEC = '_acme__codec'

let call: MockServer['call'], fields: MockServer['fields']
let admin = ''
beforeAll(async () => {
  let signIn: MockServer['signIn']
  ;({ call, signIn, fields } = await mockServer('core', 'accounts', 'resources', 'protocolsApi'))
  admin = await signIn('admin@example.com')
})

const data = async (method: string, url: string, body?: unknown) => (await call(method, url, body, admin)).body.data
const protocols = async () => ((await data('GET', '/protocols')).protocols as ProtocolInfo[])
const protocol = async (id: string) => (await protocols()).find(p => p.protocol === id)!

describe('account types in the mock', () => {
  it('lists what a type declares, what its plugin suggests and what an account may open', async () => {
    const types = (await data('GET', '/account-types')) as AccountType[]
    const codex = types.find(t => t.plugin_key === 'codex' && t.type === 'codex_oauth')!
    expect(codex.declared_protocols).toEqual([{ protocol: 'openai.responses', endpoint_id: 'responses', answer: 'passthrough' }])
    // The plugin suggests chat from the three families, and gpt-image-2 on Images only.
    expect(codex.suggested_protocols).toEqual(['anthropic.messages', 'gemini.generate', 'openai.chat'])
    expect(codex.suggested_model_protocols).toEqual([{ models: ['gpt-image-2'], protocols: ['openai.images'] }])
    // Same family first, then the other families, then plugin protocols.
    expect(codex.selectable_protocols!.map(s => [s.protocol, s.family, s.grade, s.suggested])).toEqual([
      ['openai.chat', 'openai', 'good', true],
      ['openai.images', 'openai', 'good', false],
      ['openai.responses_ws', 'openai', 'good', false],
      ['anthropic.messages', 'anthropic', 'fair', true],
      ['gemini.generate', 'gemini', 'fair', true],
      ['acme.chat', 'acme', 'fair', false]
    ])
    expect(codex.selectable_protocols![0]).toMatchObject({
      label: { en: 'OpenAI Chat Completions' },
      target_protocol: 'openai.responses',
      inbound: { provider: 'core', version: '', third_party: false },
      outbound: { provider: 'core', version: '', third_party: false },
      legacy: true
    })
    expect(codex.selectable_protocols![0].lossy_hints.length).toBeGreaterThan(0)
    expect(codex.selectable_protocols!.at(-1)!.inbound).toEqual({ provider: CODEC, version: '1.2.0', third_party: true })
    // A type declaring every protocol of its platform has nothing suggested; one without a converting protocol has nothing to open.
    const openai = types.find(t => t.plugin_key === 'openai' && t.type === 'apikey')!
    expect(openai.suggested_protocols).toEqual([])
    expect(openai.suggested_model_protocols).toEqual([])
    expect(openai.selectable_protocols!.map(s => s.protocol)).not.toContain('openai.chat')
    expect(types.find(t => t.type === 'video_key')!.selectable_protocols).toEqual([])
  })
})

describe('extra_protocols in the mock', () => {
  it('is never null, and tells why an account serves a protocol its type does not declare', async () => {
    const rows = (await data('GET', '/accounts?page_size=200')).data as Account[]
    expect(rows.every(a => Array.isArray(a.extra_protocols))).toBe(true)
    const served = (await data('GET', '/accounts/24')).served_protocols as AccountServedProtocol[]
    expect(served.find(s => s.protocol === 'openai.chat')).toMatchObject({ via: 'converted', source: 'extra', inbound_provider: 'core', outbound_provider: 'core', stale: false, models: null })
    // Ticked without a converter: kept, and marked.
    expect(served.find(s => s.protocol === 'foo.chat')).toMatchObject({ source: 'extra', stale: true })
    expect(served.find(s => s.protocol === 'anthropic.messages')?.source).toBeUndefined()
    // By a model rule on openai-main.
    const main = (await data('GET', '/accounts/19')).served_protocols as AccountServedProtocol[]
    expect(main.find(s => s.protocol === 'anthropic.messages')).toMatchObject({ source: 'model_rule', overridden_models: 1 })
  })

  it('refuses a declared, a count_tokens and a new unsupported protocol, and keeps a stale one', async () => {
    const patch = (extra_protocols: string[]) => call('PATCH', '/accounts/24', { extra_protocols }, admin)
    const bad = await patch(['anthropic.messages', 'openai.chat', 'gemini.count_tokens', 'nope.chat', 'foo.chat'])
    expect(bad.status).toBe(400)
    expect(fields(bad)).toEqual(['extra_protocols[0]', 'extra_protocols[2]', 'extra_protocols[3]'])
    expect(bad.body.error.details.fields.map((f: { code: string }) => f.code)).toEqual(['native', 'invalid', 'unsupported'])
    const ok = await patch(['foo.chat', 'acme.chat'])
    expect(ok.status).toBe(200)
    expect(ok.body.data.extra_protocols).toEqual(['foo.chat', 'acme.chat'])
    await patch(['openai.chat', 'foo.chat'])
  })

  it('counts an extra protocol as a protocol the account serves', async () => {
    const none = await call('PATCH', '/accounts/24', { protocols: [], extra_protocols: [] }, admin)
    expect(none.body.error.details.fields.map((f: { code: string }) => f.code)).toEqual(['no_protocol'])
    expect((await call('PATCH', '/accounts/24', { protocols: [] }, admin)).status).toBe(200)
    await call('PATCH', '/accounts/24', { protocols: null }, admin)
  })

  it('opens none on an account created without the field', async () => {
    const created = await call('POST', '/accounts', { name: 'conv-new', plugin_key: 'codex', type: 'codex_oauth', credentials: { access_token: 'a', refresh_token: 'r', id_token: 'i' } }, admin)
    if (created.status === 200) expect(created.body.data.extra_protocols).toEqual([])
    else expect(fields(created)?.some(f => f.startsWith('extra_protocols'))).toBe(false)
  })
})

describe('the protocols page in the mock', () => {
  it('answers each protocol with both sides, its accounts and its warnings', async () => {
    const chat = await protocol('openai.chat')
    expect(chat).toMatchObject({
      label: { en: 'OpenAI Chat Completions' },
      platform: 'openai',
      owner: 'core',
      domain: 'chat',
      inbound: {
        active: { provider: 'core', version: '', state: 'owner' },
        candidates: [{ provider: CODEC, version: '1.2.0', state: 'inactive', reason: 'owner_kept', can_activate: true }],
        choice: { provider: 'core', chosen_by: null, chosen_at: null }
      },
      outbound: { active: { provider: 'core', version: '', state: 'owner' }, candidates: [], replaceable: false },
      accounts: { extra: 2, model_rule: 0, stale: 0 },
      health: { failures_1h: 0, p99_ms: 0 },
      warnings: []
    })
    const acme = await protocol('acme.chat')
    expect(acme).toMatchObject({ owner: CODEC, inbound: { active: { provider: CODEC, state: 'owner' } }, outbound: { active: null } })
    expect(acme.health.failures_1h).toBeGreaterThan(0)
  })

  it('lists the accounts of a protocol by side', async () => {
    const page = (await call('GET', '/protocols/openai.chat/accounts', undefined, admin)).body.data as { items: ProtocolAccount[]; total: number }
    expect(page.total).toBe(2)
    expect(page.items.map(a => [a.id, a.source, a.models, a.stale]).sort()).toEqual([[24, 'extra', null, false], [30, 'extra', null, false]])
    const rule = (await data('GET', '/protocols/anthropic.messages/accounts')).items as ProtocolAccount[]
    expect(rule.map(a => [a.id, a.source, a.models])).toEqual([[19, 'model_rule', 1]])
    const declared = (await data('GET', '/protocols/openai.responses/accounts?side=outbound&page_size=200')).items as ProtocolAccount[]
    expect(declared.every(a => a.source === 'declared')).toBe(true)
    expect(declared.map(a => a.id)).toContain(30)
    expect((await call('GET', '/protocols/nope.chat/accounts', undefined, admin)).status).toBe(404)
  })

  it('answers the matrix of client and upstream protocols', async () => {
    const m = (await data('GET', '/protocols/matrix')) as ProtocolMatrix
    expect(m.protocols).toContain('acme.chat')
    expect(m.cells.find(c => c.client === 'openai.chat' && c.upstream === 'openai.responses')).toEqual({ client: 'openai.chat', upstream: 'openai.responses', domain: 'chat', grade: 'good', inbound_provider: 'core', outbound_provider: 'core' })
    // Conversions stay within a domain; an image request goes to an upstream answering with images.
    const domain = new Map(m.domains!.map(d => [d.protocol, d.domain]))
    expect(m.domains!.map(d => d.protocol)).toEqual(m.protocols)
    for (const c of m.cells) expect(c.domain === 'images' ? ['openai.responses', 'gemini.generate'] : [c.domain]).toContain(c.domain === 'images' ? c.upstream : domain.get(c.upstream))
    // acme.chat has no outbound converter: nothing is converted to it.
    expect(m.cells.some(c => c.upstream === 'acme.chat')).toBe(false)
    expect(m.cells.find(c => c.client === 'acme.chat' && c.upstream === 'anthropic.messages')?.inbound_provider).toBe(CODEC)
  })

  it('switches the inbound converter: a dry run, the confirmation of a built-in protocol, and back to the owner', async () => {
    const put = (body: unknown) => call('PUT', '/protocols/openai.chat/converters/inbound', body, admin)
    const dry = await put({ provider: CODEC, dry_run: true })
    expect(dry.body.data).toEqual({
      impact: {
        endpoints: ['chat_completions'],
        accounts: 2,
        account_types: [
          { plugin_key: 'anthropic', type: 'apikey', label: { en: 'API Key', zh: 'API Key' }, accounts: 1 },
          { plugin_key: 'codex', type: 'codex_oauth', label: expect.anything(), accounts: 1 }
        ]
      }
    })
    expect((await protocol('openai.chat')).inbound.active?.provider).toBe('core')
    const unconfirmed = await put({ provider: CODEC })
    expect([unconfirmed.status, unconfirmed.body.error.code]).toEqual([409, 'builtin_replace_unconfirmed'])
    expect(fields(await put({ provider: 'nobody' }))).toEqual(['provider'])

    const before = ((await data('GET', '/protocols/events?protocol=openai.chat')).items as ProtocolEvent[]).length
    const switched = (await put({ provider: CODEC, confirm_builtin: true })).body.data as ProtocolInfo
    expect(switched.inbound).toMatchObject({
      active: { provider: CODEC, version: '1.2.0', state: 'replaced' },
      candidates: [{ provider: 'core', state: 'inactive', reason: 'owner_kept', can_activate: true }],
      choice: { provider: CODEC, chosen_by: 'admin@example.com' }
    })
    // The account types now open it through the plugin's converter.
    const types = (await data('GET', '/account-types')) as AccountType[]
    expect(types.find(t => t.plugin_key === 'anthropic' && t.type === 'apikey')!.selectable_protocols!.find(s => s.protocol === 'openai.chat')!.inbound.third_party).toBe(true)

    const back = (await put({ provider: 'core' })).body.data as ProtocolInfo
    expect(back.inbound).toMatchObject({ active: { provider: 'core', state: 'owner' }, choice: { provider: 'core', chosen_by: null } })
    const events = (await data('GET', '/protocols/events?protocol=openai.chat')).items as ProtocolEvent[]
    expect(events.length).toBe(before + 2)
    expect(events.slice(0, 2).map(e => [e.action, e.side, e.from, e.to, e.actor])).toEqual([
      ['switch', 'inbound', CODEC, 'core', 'admin@example.com'],
      ['switch', 'inbound', 'core', CODEC, 'admin@example.com']
    ])
    expect(((await data('GET', '/protocols/events')).items as ProtocolEvent[]).some(e => e.action === 'revert' && e.actor === null)).toBe(true)
  })
})
