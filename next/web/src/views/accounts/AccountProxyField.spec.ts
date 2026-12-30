import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { defineComponent, h, reactive, ref } from 'vue'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { ApiError } from '@sub2api/host'
import type { AccountType, HubProxyTestResult } from '@/api/types'
import { i18n } from '@/i18n'
import AccountProxyField from './AccountProxyField.vue'
import { useProxyChoice, type ProxyChoice } from './useProxyChoice'

const mocks = vi.hoisted(() => ({ post: vi.fn(), denied: [] as string[], toast: vi.fn() }))
vi.mock('@sub2api/host', async (original) => ({ ...await original<object>(), api: { post: mocks.post } }))
vi.mock('@sub2api/ui', async (original) => ({ ...await original<object>(), toast: mocks.toast }))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => ({ has: (k: string) => !mocks.denied.includes(k) }) }))
vi.mock('@/composables/lookups', () => ({ useProxiesLookup: () => ({ ready: Promise.resolve() }), useProxyById: () => ref(null) }))
enableAutoUnmount(afterEach)

const TICKET = '/account-types/codex/codex_oauth/proxy-ticket'
const TEST = '/p/codex/proxy/test'
const plain = { plugin_key: 'claude', type: 'apikey' } as unknown as AccountType
const hub = { plugin_key: 'codex', type: 'codex_oauth', proxy_test: { path: TEST, permission: 'codex:manage' } } as unknown as AccountType
const reachable: HubProxyTestResult = { ok: true, verdict: 'reachable', hub: 'codex-hub', helper: 'codex-cli', target: 'https://upstream.example', status_code: 401, latency_ms: 345 }
const failed = (verdict: HubProxyTestResult['verdict'], message = ''): HubProxyTestResult => ({ ok: false, verdict, latency_ms: 7, message })

/** Answers the ticket route with the choice as the ticket, and the test route by it. */
let answers: (ticket: string) => HubProxyTestResult | Promise<HubProxyTestResult>
beforeEach(() => {
  i18n.global.locale.value = 'zh'
  mocks.denied = []
  answers = () => reachable
  mocks.post.mockReset().mockImplementation(async (path: string, body: object, opts?: { headers: Record<string, string> }) =>
    path === TICKET ? { ticket: JSON.stringify(body) } : answers(opts!.headers['X-Sub2API-Proxy-Ticket']))
})

function render(type: AccountType = hub, proxyId: number | null = null) {
  const basic = reactive({ proxy_id: proxyId })
  const errors = ref<Record<string, string>>({})
  const accountType = ref(type)
  let choice!: ProxyChoice
  const w = mount(defineComponent({
    setup() {
      choice = useProxyChoice({ basic, errors, canPasteUrl: ref(true), accountType: () => accountType.value })
      return () => h(AccountProxyField, { proxy: choice, modelValue: basic.proxy_id, 'onUpdate:modelValue': (v: number | null) => (basic.proxy_id = v) })
    }
  }), { global: { plugins: [i18n], stubs: { ProxyPicker: true } } })
  const paste = async (text: string) => {
    choice.setMode('url')
    await flushPromises()
    await w.get('[data-testid="proxy-url"]').setValue(text)
  }
  const button = () => w.get('[data-testid="proxy-hub-test"]')
  const run = async () => {
    await button().trigger('click')
    await flushPromises()
  }
  const shown = () => w.find('[data-testid="proxy-hub-result"]')
  return { w, basic, errors, accountType, choice, paste, button, run, shown }
}
const paths = () => mocks.post.mock.calls.map(([path]) => path as string)
const tickets = () => mocks.post.mock.calls.filter(([path]) => path === TICKET).map(([, body]) => body)
const noProbe = () => expect(paths().filter((p) => p.startsWith('/proxies/'))).toEqual([])

describe('a type with a Hub', () => {
  it('tests the picked proxy through the plugin, by a ticket', async () => {
    const { button, basic, run, shown } = render()
    expect(button().attributes('disabled')).toBeDefined()
    basic.proxy_id = 7
    await flushPromises()
    await run()
    expect(mocks.post.mock.calls).toEqual([
      [TICKET, { proxy_id: 7 }],
      [TEST, {}, { headers: { 'X-Sub2API-Proxy-Ticket': '{"proxy_id":7}' } }]
    ])
    expect(shown().attributes('data-verdict')).toBe('reachable')
    for (const text of ['已连通官方上游', 'codex-hub · codex-cli', 'https://upstream.example', '401', '345 ms']) expect(shown().text()).toContain(text)
  })

  it('tests a pasted URL the same way, also on Enter, and leaves it in the field', async () => {
    const { w, paste, shown, choice } = render()
    await paste(' socks5://u:p@h:1080 ')
    await w.get('[data-testid="proxy-url"]').trigger('keydown', { key: 'Enter' })
    await flushPromises()
    expect(paths()).toEqual([TICKET, TEST])
    expect(tickets()).toEqual([{ proxy_url: 'socks5://u:p@h:1080' }])
    expect(shown().exists()).toBe(true)
    expect(choice.urlToSend.value).toBe('socks5://u:p@h:1080')
  })

  it.each<[HubProxyTestResult['verdict'], string]>([
    ['edge_blocked', 'Cloudflare / WAF 质询拦截（HTML 403）'], ['proxy_error', '代理不可用'], ['upstream_error', '没有返回有效响应'], ['invalid_proxy', '代理地址无效']
  ])('explains %s', async (verdict, text) => {
    answers = () => ({ ...failed(verdict, 'refused / 被拒绝'), error_code: 'some_code' })
    const { run, shown } = render(hub, 7)
    await run()
    for (const part of [text, '被拒绝', 'some_code', '7 ms']) expect(shown().text()).toContain(part)
    expect(shown().text()).not.toContain('refused')
    expect(shown().attributes('role')).toBe(verdict === 'edge_blocked' ? 'status' : 'alert')
    noProbe()
  })

  it.each<[HubProxyTestResult['verdict'], number]>([['reachable', 2], ['edge_blocked', 2]])('finds the protocol of a pasted proxy: http is %s', async (verdict, sent) => {
    answers = (ticket) => (ticket.includes('http://') ? { ...reachable, ok: verdict === 'reachable', verdict } : failed('proxy_error'))
    const { paste, run, shown, choice } = render()
    await paste('h:1080:us/er:p')
    await run()
    expect(tickets()).toEqual([{ proxy_url: 'socks5://us%2Fer:p@h:1080' }, { proxy_url: 'http://us%2Fer:p@h:1080' }].slice(0, sent))
    expect(choice.url.value).toBe('http://us%2Fer:p@h:1080')
    expect(shown().attributes('data-verdict')).toBe(verdict)
    noProbe()
  })

  it('lists what each protocol ran into when none connects', async () => {
    answers = (ticket) => failed('proxy_error', ticket.includes('socks5') ? 'no greeting' : 'refused')
    const { paste, run, shown, choice } = render()
    await paste('h:1080')
    await run()
    expect(tickets()).toHaveLength(3)
    expect(shown().text()).toContain('socks5: no greeting; http: refused; https: refused')
    expect(choice.url.value).toBe('h:1080')
  })

  it('stops at an answer that no protocol changes', async () => {
    mocks.post.mockImplementation(async (path: string) => {
      if (path === TICKET) return { ticket: 't' }
      throw new ApiError(502, { code: 'hub_unreachable', message: 'cannot reach Codex Hub / 无法连接 Codex Hub' })
    })
    const { paste, run, shown } = render()
    await paste('h:1080')
    await run()
    expect(paths()).toEqual([TICKET, TEST])
    expect(shown().attributes('data-verdict')).toBe('not_run')
    expect(shown().text()).toContain('无法连接 Codex Hub')
  })

  it('shows a refused proxy under the field and sends no test', async () => {
    mocks.post.mockRejectedValue(new ApiError(400, { code: 'invalid_argument', message: 'invalid', details: { fields: [{ field: 'proxy_url', code: 'invalid', message: 'missing port' }] } }))
    const { w, paste, run, shown } = render()
    await paste('http://h')
    await run()
    expect(paths()).toEqual([TICKET])
    expect(w.text()).toContain('missing port')
    expect(shown().exists()).toBe(false)
  })

  it('forgets the result once the proxy, the mode or the type changes, and drops a late answer', async () => {
    const { basic, run, shown, choice, accountType } = render(hub, 7)
    await run()
    expect(shown().exists()).toBe(true)
    choice.setMode('url')
    await flushPromises()
    expect(shown().exists()).toBe(false)
    choice.setMode('existing')
    accountType.value = { ...hub, plugin_key: 'grok_build' } as AccountType
    await flushPromises()
    expect(shown().exists()).toBe(false)
    accountType.value = hub

    let finish = (_r: HubProxyTestResult) => {}
    answers = () => new Promise((resolve) => (finish = resolve))
    await run()
    basic.proxy_id = 8
    finish(reachable)
    await flushPromises()
    expect(shown().exists()).toBe(false)
  })

  it('needs the permission of the plugin route', async () => {
    mocks.denied = ['plugin.codex:codex:manage']
    const { button, run } = render(hub, 7)
    expect(button().attributes('disabled')).toBeDefined()
    expect(button().attributes('title')).toContain('plugin.codex:codex:manage')
    await run()
    expect(paths()).toEqual([])
  })

  it('settles the protocol before a save or an authorization, and only then', async () => {
    answers = (ticket) => (ticket.includes('https://') ? reachable : failed('proxy_error'))
    const { paste, choice, errors } = render(hub, 7)
    expect(await choice.resolve()).toBe(true)
    await paste('http://h:1')
    expect(await choice.resolve()).toBe(true)
    expect(paths()).toEqual([])

    await paste('h:1')
    expect(await choice.ticket()).toBe('{"proxy_url":"https://h:1"}')
    expect(choice.urlToSend.value).toBe('https://h:1')

    answers = () => failed('proxy_error')
    await paste('h:2')
    expect(await choice.resolve()).toBe(false)
    expect(errors.value.proxy_url).toContain('未能确定代理协议')
    noProbe()
  })
})

describe('any other type', () => {
  it('has no test for a picked proxy and probes a pasted one on this node', async () => {
    mocks.post.mockReset().mockResolvedValue({ ok: true, protocol: 'http', ip: '1.2.3.4', proxy_id: 42, proxy_created: true, attempts: [] })
    const { w, paste, basic, choice } = render(plain, 7)
    expect(w.find('[data-testid="proxy-hub-test"]').exists()).toBe(false)
    await paste('h:8443:u:p')
    expect(await choice.resolve()).toBe(true)
    expect(w.find('[data-testid="proxy-hub-test"]').exists()).toBe(false)
    await w.get('[data-testid="proxy-url-probe"]').trigger('click')
    await flushPromises()
    expect(mocks.post.mock.calls).toEqual([['/proxies/probe', { proxy_url: 'h:8443:u:p', save: true }]])
    expect(basic.proxy_id).toBe(42)
  })
})
