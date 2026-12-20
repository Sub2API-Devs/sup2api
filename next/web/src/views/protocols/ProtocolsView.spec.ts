import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { ApiError } from '@sub2api/host'
import { confirmState, settleConfirm } from '@sub2api/ui'
import { i18n } from '@/i18n'
import type { ProtocolEvent, ProtocolInfo } from '@/api/types'

const mocks = vi.hoisted(() => ({ list: vi.fn(), toast: vi.fn(), get: vi.fn(), put: vi.fn(), perms: null as string[] | null, route: null as unknown as { query: Record<string, string> } }))
vi.mock('@sub2api/host', async (original) => ({ ...(await original<object>()), api: { get: mocks.get, put: mocks.put, list: mocks.list } }))
vi.mock('@sub2api/ui', async (original) => ({ ...(await original<object>()), toast: mocks.toast }))
vi.mock('vue-router', async () => {
  const { reactive } = await import('vue')
  mocks.route = reactive({ query: {} })
  return {
    useRoute: () => mocks.route,
    useRouter: () => ({ replace: (to: { query: Record<string, string> }) => (mocks.route.query = to.query) }),
    RouterLink: { props: ['to'], template: '<a :data-to="JSON.stringify(to)"><slot /></a>' }
  }
})
vi.mock('@/stores/auth', () => ({ useAuthStore: () => ({ has: (p: string) => !mocks.perms || mocks.perms.includes(p) }) }))
enableAutoUnmount(afterEach)

import ProtocolsView from './ProtocolsView.vue'
import { CODEC, acmeChat, chat, chatReplaced, protocol } from './fixtures'
import { resetProviderNames } from './providerNames'

const tt = (key: string, named: Record<string, unknown> = {}) => i18n.global.t(key, named)
const revert = (id: number, p: string): ProtocolEvent => ({ id, at: new Date().toISOString(), action: 'revert', protocol: p, side: 'inbound', from: CODEC, to: 'core', actor: null, reason: 'no_longer_declared' })

/** What the server holds: GET answers from it, so a reload shows what a test changed. */
let server: { protocols: ProtocolInfo[]; events: ProtocolEvent[] }

function serve() {
  mocks.get.mockImplementation(async (path: string, query: Record<string, unknown> = {}) => {
    if (path === '/protocols') return { protocols: [...server.protocols] }
    if (path === '/protocols/events') return { items: server.events.filter((e) => !query.protocol || e.protocol === query.protocol) }
    if (path === '/protocols/matrix') return { protocols: ['openai.chat', 'openai.responses'], cells: [{ client: 'openai.chat', upstream: 'openai.responses', grade: 'good', inbound_provider: 'core', outbound_provider: 'core' }] }
    if (path.endsWith('/accounts')) return { items: [{ id: 7, name: 'acct-7', plugin_key: 'codex', type: 'oauth', source: 'extra', models: null, stale: true }], total: 1 }
    return []
  })
}

async function render(query: Record<string, string> = {}) {
  mocks.route.query = query
  const w = mount(ProtocolsView, { global: { plugins: [i18n], stubs: { teleport: true } } })
  await flushPromises()
  return w
}
type W = Awaited<ReturnType<typeof render>>
const rowIds = (w: W) => w.findAll('tr[data-protocol]').map((r) => r.attributes('data-protocol'))
const row = (w: W, id: string) => w.get(`tr[data-protocol="${id}"]`)
const calls = (path: string) => mocks.get.mock.calls.filter((c) => c[0] === path).length

describe('ProtocolsView', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    mocks.perms = null
    confirmState.current = null
    resetProviderNames()
    mocks.list.mockResolvedValue({ items: [{ key: 'acme', name: { en: 'Acme', zh: 'Acme 平台' } }], page: { total: 1 } })
    localStorage.clear()
    i18n.global.locale.value = 'zh'
    server = {
      protocols: [chat(), protocol('openai.responses', { accounts: { extra: 12, model_rule: 3, stale: 2 }, warnings: [{ code: 'stale_accounts', message: 'x' }] }), acmeChat()],
      events: []
    }
    serve()
    mocks.put.mockImplementation(async (_path: string, body: { dry_run?: boolean }) => (body.dry_run ? { impact: { endpoints: ['chat_completions'], accounts: 2, account_types: [] } } : chat()))
  })

  it('lists every protocol with its owner, converters and accounts', async () => {
    server.protocols[0] = chatReplaced()
    const w = await render()
    expect(rowIds(w)).toEqual(['openai.chat', 'openai.responses', 'acme.chat'])
    const replaced = row(w, 'openai.chat').get('[data-testid="protocol-inbound"]')
    expect(replaced.text()).toContain('v1.2.0')
    expect(replaced.text()).toContain(tt('protocols.state.replaced'))
    expect(replaced.text()).toContain(tt('protocols.inactiveCount', { n: 1 }))
    expect(replaced.get('[data-testid="protocol-health"]').text()).toBe(tt('protocols.health.failures', { n: 8 }))
    expect(row(w, 'openai.chat').text()).toContain(tt('protocols.owner.core'))
    const responses = row(w, 'openai.responses')
    expect(responses.get('[data-testid="protocol-inbound"]').text()).toBe(tt('protocols.provider.builtin'))
    expect(responses.get('[data-testid="protocol-accounts-cell"]').text()).toContain(`${tt('protocols.accounts.extra', { n: 12 })} · ${tt('protocols.accounts.modelRule', { n: 3 })}`)
    expect(responses.get('[data-testid="protocol-accounts-cell"]').text()).toContain(tt('protocols.accounts.stale', { n: 2 }))
    expect(responses.get('[data-testid="protocol-warnings"]').attributes('aria-label')).toBe(tt('protocols.warnings.stale_accounts'))
    // A plugin's protocol links to the plugin; nothing converts it outbound.
    expect(row(w, 'acme.chat').get('a[data-to]').attributes('data-to')).toBe('"/plugins/acme"')
    expect(row(w, 'acme.chat').get('a[data-to]').text()).toBe('Acme 平台')
    expect(row(w, 'acme.chat').findAll('td')[3].text()).toBe(tt('protocols.state.notProvided'))
    expect(row(w, 'acme.chat').get('[data-testid="protocol-domain"]').text()).toBe(tt('protocols.domains.chat'))
  })

  it('lists by domain, filters by it, and says an inbound-only protocol has no outbound converter', async () => {
    const inboundOnly = { active: null, candidates: [], replaceable: false }
    server.protocols = [
      protocol('openai.embeddings', { domain: 'embeddings' }),
      protocol('openai.images', { domain: 'images', outbound: inboundOnly }),
      chat(),
      protocol('gemini.embed', { domain: 'embeddings', outbound: inboundOnly }),
      protocol('anthropic.messages')
    ]
    const w = await render()
    expect(rowIds(w)).toEqual(['openai.chat', 'anthropic.messages', 'openai.images', 'openai.embeddings', 'gemini.embed'])
    expect(row(w, 'openai.images').get('[data-testid="protocol-domain"]').text()).toBe(tt('protocols.domains.images'))
    expect(row(w, 'gemini.embed').get('[data-testid="protocol-outbound-none"]').text()).toBe(tt('protocols.state.notProvided'))
    expect(row(w, 'openai.embeddings').find('[data-testid="protocol-outbound-none"]').exists()).toBe(false)
    const select = w.findAllComponents({ name: 'SSelect' }).find((c) => c.attributes('data-testid') === 'protocols-domain')!
    expect((select.props('options') as Array<{ value: string }>).map((o) => o.value)).toEqual(['chat', 'images', 'embeddings'])
    select.vm.$emit('update:modelValue', 'embeddings')
    await flushPromises()
    expect(rowIds(w)).toEqual(['openai.embeddings', 'gemini.embed'])
    expect(calls('/protocols')).toBe(1)
  })

  it('filters by search and by "needs attention" here, without asking the server again', async () => {
    server.protocols.push(protocol('anthropic.messages'))
    const w = await render()
    await w.get('input[data-testid="protocols-attention"]').setValue(true)
    expect(rowIds(w)).toEqual(['openai.chat', 'openai.responses', 'acme.chat'])
    await w.get('[data-testid="protocols-search"]').setValue('zzz')
    expect(rowIds(w)).toEqual([])
    expect(w.text()).toContain(tt('protocols.empty.filtered'))
    expect(calls('/protocols')).toBe(1)
  })

  it('tells of the automatic reverts of the last days until dismissed, and again after a later one', async () => {
    server.events = [revert(9, 'openai.chat'), revert(4, 'acme.chat'), revert(3, 'openai.chat')]
    let w = await render()
    expect(mocks.get).toHaveBeenCalledWith('/protocols/events', { since: expect.any(String) })
    const banner = w.get('[data-testid="protocols-reverted"]')
    expect(banner.text()).toContain(tt('protocols.reverted.banner', { n: 2 }))
    await w.get('[data-testid="protocols-reverted-view"]').trigger('click')
    expect(mocks.route.query).toEqual({ protocol: 'openai.chat', tab: 'events' })
    w.findComponent({ name: 'SAlert' }).vm.$emit('dismiss')
    await flushPromises()
    expect(w.find('[data-testid="protocols-reverted"]').exists()).toBe(false)
    w.unmount()
    w = await render()
    expect(w.find('[data-testid="protocols-reverted"]').exists()).toBe(false)
    w.unmount()
    server.events.unshift(revert(10, 'acme.chat'))
    w = await render()
    expect(w.find('[data-testid="protocols-reverted"]').exists()).toBe(true)
  })

  it('opens the drawer the address names, and writes the row and the tab clicked into the address', async () => {
    const w = await render({ protocol: 'openai.chat', tab: 'events' })
    expect(w.find('[data-testid="protocol-events"]').exists()).toBe(true)
    expect(mocks.get).toHaveBeenCalledWith('/protocols/events', { protocol: 'openai.chat' })
    await row(w, 'acme.chat').trigger('click')
    expect(mocks.route.query).toEqual({ protocol: 'acme.chat', tab: 'converters' })
    await flushPromises()
    expect(w.find('[data-testid="protocol-converters"]').exists()).toBe(true)
    await row(w, 'openai.responses').get('[data-testid="protocol-accounts-cell"]').trigger('click')
    await flushPromises()
    expect(mocks.route.query).toEqual({ protocol: 'openai.responses', tab: 'accounts' })
    expect(mocks.get).toHaveBeenCalledWith('/protocols/openai.responses/accounts', { side: 'inbound', page: 1, page_size: 20, stale: undefined })
    expect(w.get('[data-testid="protocol-accounts"]').text()).toContain('acct-7')
    await w.get('input[data-testid="protocol-accounts-stale"]').setValue(true)
    await flushPromises()
    expect(mocks.get).toHaveBeenLastCalledWith('/protocols/openai.responses/accounts', { side: 'inbound', page: 1, page_size: 20, stale: 'true' })
  })

  it('switches a built-in converter after the impact is confirmed, then reloads', async () => {
    const w = await render({ protocol: 'openai.chat' })
    const apply = w.get('[data-testid="inbound-switch"]')
    expect(apply.attributes('disabled')).toBeDefined()
    await w.get(`[data-testid="inbound-option-${CODEC}"] input`).setValue(true)
    expect(apply.attributes('disabled')).toBeUndefined()
    await apply.trigger('click')
    await flushPromises()
    expect(mocks.put).toHaveBeenCalledTimes(1)
    expect(mocks.put).toHaveBeenLastCalledWith('/protocols/openai.chat/converters/inbound', { provider: CODEC, dry_run: true })
    expect(confirmState.current).toMatchObject({ danger: true, title: tt('protocols.switch.builtinTitle') })
    server.protocols[0] = chatReplaced()
    settleConfirm(true)
    await flushPromises()
    expect(mocks.put).toHaveBeenLastCalledWith('/protocols/openai.chat/converters/inbound', { provider: CODEC, confirm_builtin: true })
    expect(calls('/protocols')).toBe(2)
    expect(w.get(`[data-testid="inbound-option-${CODEC}"]`).text()).toContain(tt('protocols.state.activeReplaced'))
    expect(w.get('[data-testid="inbound-chosen"]').text()).toContain('admin@example.com')
    expect(w.get('[data-testid="inbound-switch"]').attributes('disabled')).toBeDefined()
  })

  it('offers no switch where the owner is the only provider', async () => {
    const w = await render({ protocol: 'openai.responses' })
    expect(w.find('[data-testid="inbound-option-core"]').exists()).toBe(true)
    expect(w.find('[data-testid="inbound-switch"]').exists()).toBe(false)
  })

  it('reloads after 409 builtin_replace_unconfirmed, so the next confirmation is of what the server holds', async () => {
    const w = await render({ protocol: 'acme.chat' })
    await w.get(`[data-testid="inbound-option-${CODEC}"] input`).setValue(true)
    await w.get('[data-testid="inbound-switch"]').trigger('click')
    await flushPromises()
    // A plugin's protocol is switched with the provider alone...
    mocks.put.mockRejectedValueOnce(new ApiError(409, { code: 'builtin_replace_unconfirmed', message: 'needs confirm_builtin' }))
    // ...but it became the core's meanwhile.
    server.protocols[2] = { ...acmeChat(), owner: 'core' }
    settleConfirm(true)
    await flushPromises()
    expect(mocks.put.mock.calls).toEqual([['/protocols/acme.chat/converters/inbound', { provider: CODEC }]])
    expect(calls('/protocols')).toBe(2)
    expect(w.get('[data-testid="protocol-owner"]').text()).toContain(tt('protocols.owner.core'))
    // The same click now takes the built-in path: the impact first.
    await w.get('[data-testid="inbound-switch"]').trigger('click')
    await flushPromises()
    expect(mocks.put).toHaveBeenLastCalledWith('/protocols/acme.chat/converters/inbound', { provider: CODEC, dry_run: true })
  })

  it('shows the converters read-only without plugin:manage, and no accounts without account:read', async () => {
    mocks.perms = ['plugin:read']
    const w = await render({ protocol: 'openai.chat', tab: 'accounts' })
    // The accounts tab is not the viewer's: the converters are shown instead, and nothing asks for accounts.
    expect(w.find('[data-testid="protocol-accounts"]').exists()).toBe(false)
    expect(w.find('[data-testid="protocol-converters"]').exists()).toBe(true)
    expect(w.findAll('[role="tab"]').map((x) => x.text())).toEqual([tt('protocols.drawer.tabs.converters'), tt('protocols.drawer.tabs.events')])
    expect(w.find('[data-testid="inbound-switch"]').exists()).toBe(false)
    expect(w.get(`[data-testid="inbound-option-${CODEC}"] input`).attributes('disabled')).toBeDefined()
    expect(w.get(`[data-testid="inbound-option-${CODEC}"] [data-testid="inbound-reason"]`).text()).toBe(tt('protocols.reasons.owner_kept'))
    await row(w, 'openai.responses').get('[data-testid="protocol-accounts-cell"]').trigger('click')
    expect(mocks.route.query).toEqual({ protocol: 'openai.chat', tab: 'accounts' })
    expect(mocks.get.mock.calls.some((c) => String(c[0]).endsWith('/accounts'))).toBe(false)
  })

  it('splits the conversion matrix by the domain of the client protocols', async () => {
    const cell = (client: string, upstream: string, domain?: string) => ({ client, upstream, domain, grade: 'fair', inbound_provider: 'core', outbound_provider: 'core' })
    mocks.get.mockImplementation(async (path: string) => {
      if (path === '/protocols/matrix')
        return {
          protocols: ['openai.chat', 'openai.responses', 'openai.images', 'openai.embeddings', 'gemini.generate', 'gemini.batch_embed', 'gemini.embed'],
          domains: [{ protocol: 'gemini.embed', domain: 'embeddings' }],
          cells: [cell('openai.embeddings', 'gemini.batch_embed', 'embeddings'), cell('openai.chat', 'gemini.generate', 'chat'), cell('openai.images', 'gemini.generate', 'images'), cell('openai.images', 'openai.responses', 'images'), cell('gemini.embed', 'openai.embeddings')]
        }
      if (path === '/protocols') return { protocols: [chat()] }
      return { items: [] }
    })
    const w = await render()
    w.findComponent({ name: 'SSegmented' }).vm.$emit('update:modelValue', 'matrix')
    await flushPromises()
    const sections = w.findAll('[data-testid="conversion-matrix"] section[data-domain]')
    expect(sections.map((s) => s.attributes('data-domain'))).toEqual(['chat', 'images', 'embeddings'])
    expect(w.findAll('[data-testid="matrix-domain"]').map((h) => h.text())).toEqual(['chat', 'images', 'embeddings'].map((d) => tt(`protocols.domains.${d}`)))
    // Each table has the upstreams of its own clients only.
    expect(sections[1].findAll('thead th').length).toBe(3)
    expect(sections[1].find('[data-testid="matrix-openai.images-openai.responses"]').exists()).toBe(true)
    expect(sections[2].findAll('tbody tr').length).toBe(2)
    expect(sections[2].find('[data-testid="matrix-gemini.embed-openai.embeddings"] [data-testid="conversion-grade"]').exists()).toBe(true)
  })

  it('shows the conversion matrix, read only', async () => {
    const w = await render()
    w.findComponent({ name: 'SSegmented' }).vm.$emit('update:modelValue', 'matrix')
    await flushPromises()
    expect(mocks.get).toHaveBeenCalledWith('/protocols/matrix')
    expect(w.get('[data-testid="matrix-openai.chat-openai.responses"]').find('[data-testid="conversion-grade"]').exists()).toBe(true)
    // One domain: no titles.
    expect(w.find('[data-testid="matrix-domain"]').exists()).toBe(false)
    expect(w.find('tr[data-protocol]').exists()).toBe(false)
  })

  it('opens on the search, filters and view the address names, an unknown view as the list', async () => {
    server.protocols.push(protocol('anthropic.messages'))
    const w = await render({ q: 'chat', attention: 'true', view: 'bogus' })
    expect((w.get('[data-testid="protocols-search"]').element as HTMLInputElement).value).toBe('chat')
    expect(rowIds(w)).toEqual(['openai.chat', 'acme.chat'])
    const matrix = await render({ view: 'matrix', domain: 'chat' })
    expect(matrix.find('[data-testid="conversion-matrix"]').exists()).toBe(true)
    expect(matrix.find('tr[data-protocol]').exists()).toBe(false)
  })

  it('writes the search and the filters into the address beside the drawer, which keeps them', async () => {
    vi.useFakeTimers()
    try {
      const w = await render()
      await w.get('[data-testid="protocols-search"]').setValue('chat')
      await w.get('input[data-testid="protocols-attention"]').setValue(true)
      await vi.advanceTimersByTimeAsync(300)
      expect(mocks.route.query).toEqual({ q: 'chat', attention: 'true' })
      await row(w, 'acme.chat').trigger('click')
      expect(mocks.route.query).toEqual({ q: 'chat', attention: 'true', protocol: 'acme.chat', tab: 'converters' })
      await vi.advanceTimersByTimeAsync(300)
      expect((w.get('[data-testid="protocols-search"]').element as HTMLInputElement).value).toBe('chat')
      w.findComponent({ name: 'SSegmented' }).vm.$emit('update:modelValue', 'matrix')
      await vi.advanceTimersByTimeAsync(300)
      expect(mocks.route.query).toEqual({ q: 'chat', attention: 'true', view: 'matrix', protocol: 'acme.chat', tab: 'converters' })
    } finally {
      vi.useRealTimers()
    }
  })

  it('tells of a protocol the address names but the server does not list, and drops it from the address', async () => {
    const w = await render({ protocol: 'gone.chat', tab: 'events', keep: '1' })
    expect(mocks.toast).toHaveBeenCalledWith(tt('protocols.drawer.notFound'), 'warning')
    expect(mocks.route.query).toEqual({ keep: '1' })
    expect(w.find('[data-testid="protocol-drawer"]').exists()).toBe(false)
    expect(mocks.toast).toHaveBeenCalledTimes(1)
  })

  it('does not ask for the plugin names again once refused, and shows their ids', async () => {
    mocks.list.mockRejectedValue(new ApiError(403, { code: 'permission_denied', message: 'no' }))
    let w = await render({ protocol: 'acme.chat' })
    expect(row(w, 'acme.chat').get('a[data-to]').text()).toBe('acme')
    w.unmount()
    w = await render()
    expect(mocks.list).toHaveBeenCalledTimes(1)
    // Any other failure is tried again by the next caller.
    resetProviderNames()
    mocks.list.mockClear()
    mocks.list.mockRejectedValue(new Error('network'))
    w.unmount()
    await render()
    await render()
    expect(mocks.list.mock.calls.length).toBeGreaterThan(1)
  })
})
