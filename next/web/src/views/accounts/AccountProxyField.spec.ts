import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { defineComponent, h, reactive, ref } from 'vue'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { ApiError } from '@sub2api/host'
import type { AccountProxyTestResult, AccountType, ProxyTestVerdict } from '@/api/types'
import { i18n } from '@/i18n'
import AccountProxyField from './AccountProxyField.vue'
import { useProxyChoice, type ProxyChoice } from './useProxyChoice'

const mocks = vi.hoisted(() => ({ post: vi.fn() }))
vi.mock('@sub2api/host', async (original) => ({ ...await original<object>(), api: { post: mocks.post } }))
vi.mock('@/composables/lookups', () => ({ useProxyById: () => ref(null) }))
enableAutoUnmount(afterEach)

const type = (plugin_key: string, name: string) => ({ plugin_key, type: name }) as unknown as AccountType
const testPath = (at: AccountType) => `/account-types/${at.plugin_key}/${at.type}/proxy/test`
const codex = type('codex', 'codex_oauth')
const TICKET = '/account-types/codex/codex_oauth/proxy-ticket'
/** From the type's plugin, against its upstream. */
const upstream: AccountProxyTestResult = { ok: true, verdict: 'reachable', via: 'codex-cli', target: 'https://upstream.example', status_code: 401, latency_ms: 345 }
/** From the core's own probe. */
const probe: AccountProxyTestResult = { ok: true, verdict: 'reachable', ip: '1.2.3.4', location: { ip: '1.2.3.4', country_code: 'JP', timezone: 'Asia/Tokyo' }, status_code: 200, latency_ms: 88 }
const failed = (verdict: ProxyTestVerdict, message = ''): AccountProxyTestResult => ({ ok: false, verdict, latency_ms: 7, message })
const refused = (field: string, message: string) => new ApiError(400, { code: 'invalid_argument', message: 'invalid', details: { fields: [{ field, code: 'invalid', message }] } })
const TYPES: [string, AccountType, AccountProxyTestResult, string[]][] = [
  ['openai', type('openai', 'apikey'), probe, ['1.2.3.4', 'JP · Asia/Tokyo', '200', '88 ms']],
  ['claude', type('claude', 'apikey'), probe, ['1.2.3.4', 'JP · Asia/Tokyo', '200', '88 ms']],
  ['codex', codex, upstream, ['codex-cli', 'https://upstream.example', '401', '345 ms']],
  ['grok_build', type('grok_build', 'grok_oauth'), upstream, ['codex-cli', 'https://upstream.example', '401', '345 ms']]
]

beforeEach(() => {
  i18n.global.locale.value = 'zh'
  mocks.post.mockReset().mockResolvedValue(upstream)
})

function render(at: AccountType | null = codex, proxyId: number | null = null, accountId?: number) {
  const basic = reactive({ proxy_id: proxyId })
  const errors = ref<Record<string, string>>({})
  const accountType = ref(at)
  let choice!: ProxyChoice
  const w = mount(defineComponent({
    setup() {
      choice = useProxyChoice({ basic, errors, canPasteUrl: ref(true), accountType: () => accountType.value, accountId: () => accountId })
      return () => h(AccountProxyField, { proxy: choice, modelValue: basic.proxy_id, 'onUpdate:modelValue': (v: number | null) => (basic.proxy_id = v) })
    }
  }), { global: { plugins: [i18n], stubs: { ProxyPicker: true, AccountProxySummary: true } } })
  const paste = async (text: string) => {
    choice.setMode('url')
    await flushPromises()
    await w.get('[data-testid="proxy-url"]').setValue(text)
  }
  const button = () => w.get('[data-testid="proxy-test"]')
  const run = async () => {
    await button().trigger('click')
    await flushPromises()
  }
  const shown = () => w.find('[data-testid="proxy-test-result"]')
  return { w, basic, errors, accountType, choice, paste, button, run, shown }
}
const calls = () => mocks.post.mock.calls

describe.each(TYPES)('the proxy test of %s', (_name, at, answer, facts) => {
  beforeEach(() => void mocks.post.mockResolvedValue(answer))

  it('tests the picked proxy', async () => {
    const { button, basic, run, shown } = render(at)
    expect(button().text()).toBe('测试代理')
    expect(button().attributes('disabled')).toBeDefined()
    basic.proxy_id = 7
    await flushPromises()
    await run()
    expect(calls()).toEqual([[testPath(at), { proxy_id: 7 }]])
    expect(shown().attributes('data-verdict')).toBe('reachable')
    expect(shown().attributes('role')).toBe('status')
    for (const text of ['代理可用', ...facts]) expect(shown().text()).toContain(text)
  })

  it('tests a pasted URL, also on Enter, and leaves it as written', async () => {
    const { w, paste, button, shown, choice } = render(at, null, 5)
    await paste('  ')
    expect(button().attributes('disabled')).toBeDefined()
    await paste(' socks5://u:p@h:1080 ')
    await w.get('[data-testid="proxy-url"]').trigger('keydown', { key: 'Enter' })
    await flushPromises()
    expect(calls()).toEqual([[testPath(at), { proxy_url: 'socks5://u:p@h:1080', account_id: 5 }]])
    expect(shown().exists()).toBe(true)
    expect(choice.urlToSend.value).toBe('socks5://u:p@h:1080')
  })

  it('takes the protocol found for a pasted address without one, in one request', async () => {
    mocks.post.mockResolvedValue({ ...answer, protocol: 'http', proxy_url: 'http://u:p@h:1080' })
    const { paste, run, shown, choice } = render(at)
    await paste('h:1080:u:p')
    await run()
    expect(calls()).toEqual([[testPath(at), { proxy_url: 'h:1080:u:p' }]])
    expect(choice.url.value).toBe('http://u:p@h:1080')
    expect(shown().attributes('data-verdict')).toBe('reachable')
  })
})

describe('the outcome', () => {
  it.each<[ProxyTestVerdict, string]>([
    ['edge_blocked', '出口 IP 被上游 Cloudflare / WAF 质询拦截（HTML 403）'], ['proxy_error', '代理不可用'], ['upstream_error', '没有返回有效响应'], ['invalid_proxy', '代理地址无效']
  ])('explains %s', async (verdict, text) => {
    mocks.post.mockResolvedValue({ ...failed(verdict, 'refused / 被拒绝'), status_code: 403, target: 'https://upstream.example', error_code: 'some_code' })
    const { run, shown } = render(codex, 7)
    await run()
    for (const part of [text, '被拒绝', 'some_code', '403', '7 ms', 'https://upstream.example']) expect(shown().text()).toContain(part)
    expect(shown().text()).not.toContain('refused')
    expect(shown().attributes('role')).toBe(verdict === 'edge_blocked' ? 'status' : 'alert')
  })

  it('is no success when the answer is not ok', async () => {
    mocks.post.mockResolvedValue({ ...upstream, ok: false })
    const { run, shown } = render(codex, 7)
    await run()
    expect(shown().attributes('role')).toBe('alert')
    expect(shown().text()).not.toContain('代理可用')
  })

  it('takes the protocol of a proxy that connects but is turned away', async () => {
    mocks.post.mockResolvedValue({ ...failed('edge_blocked'), proxy_url: 'socks5://h:1080' })
    const { paste, run, shown, choice } = render()
    await paste('h:1080')
    await run()
    expect(choice.url.value).toBe('socks5://h:1080')
    expect(shown().attributes('data-verdict')).toBe('edge_blocked')
  })

  it.each([
    [502, 'unavailable', 'cannot reach the service / 无法连接服务', '无法连接服务'],
    [403, 'forbidden_proxy', 'this proxy is not yours / 无权使用该代理', '无权使用该代理']
  ])('says why the test did not run: %i', async (status, code, message, text) => {
    mocks.post.mockRejectedValue(new ApiError(status, { code, message }))
    const { run, shown } = render(codex, 7)
    await run()
    expect(shown().attributes('data-verdict')).toBe('not_run')
    expect(shown().text()).toContain(text)
  })

  it.each(['proxy_url', 'proxy_id'])('shows a refused %s under the field, until the next test', async (field) => {
    mocks.post.mockRejectedValueOnce(refused(field, 'not allowed'))
    const { w, paste, run, shown } = render(codex, 7)
    if (field === 'proxy_url') await paste('http://h')
    await run()
    expect(w.text()).toContain('not allowed')
    expect(shown().exists()).toBe(false)
    await run()
    expect(w.text()).not.toContain('not allowed')
    expect(shown().exists()).toBe(true)
  })

  it('is forgotten once the proxy, the mode or the type changes, and a late one is dropped', async () => {
    const { basic, paste, run, shown, choice, accountType } = render(codex, 7)
    await run()
    expect(shown().exists()).toBe(true)
    choice.setMode('url')
    await flushPromises()
    expect(shown().exists()).toBe(false)
    await paste('http://h:1')
    await run()
    expect(shown().exists()).toBe(true)
    await paste('http://h:2')
    expect(shown().exists()).toBe(false)
    choice.setMode('existing')
    await run()
    accountType.value = TYPES[0][1]
    await flushPromises()
    expect(shown().exists()).toBe(false)

    let finish = (_r: AccountProxyTestResult) => {}
    mocks.post.mockImplementation(() => new Promise((resolve) => (finish = resolve)))
    await run()
    basic.proxy_id = 8
    finish(upstream)
    await flushPromises()
    expect(shown().exists()).toBe(false)
  })
})

describe('before a save or an authorization', () => {
  it('sends nothing for a picked proxy, none, or a URL with a protocol', async () => {
    const { paste, choice } = render(codex, 7)
    expect(await choice.resolve()).toBe(true)
    await paste('')
    expect(await choice.resolve()).toBe(true)
    await paste('http://h:1')
    expect(await choice.resolve()).toBe(true)
    expect(calls()).toEqual([])
  })

  it('settles the protocol once, then takes the ticket of the whole URL', async () => {
    mocks.post.mockImplementation(async (path: string) => (path === TICKET ? { ticket: 'sealed' } : { ...upstream, proxy_url: 'https://h:1' }))
    const { paste, choice } = render()
    await paste('h:1')
    expect(await choice.ticket()).toBe('sealed')
    expect(await choice.ticket()).toBe('sealed')
    expect(calls()).toEqual([[testPath(codex), { proxy_url: 'h:1' }], [TICKET, { proxy_url: 'https://h:1' }], [TICKET, { proxy_url: 'https://h:1' }]])
  })

  it('stops with the reason when no protocol connects', async () => {
    const { paste, choice, errors } = render()
    await paste('h:1')
    mocks.post.mockResolvedValueOnce(failed('proxy_error', 'no protocol works / 所有协议均失败'))
    expect(await choice.resolve()).toBe(false)
    expect(errors.value.proxy_url).toBe('所有协议均失败')
    mocks.post.mockResolvedValueOnce(failed('proxy_error'))
    expect(await choice.resolve()).toBe(false)
    expect(errors.value.proxy_url).toContain('未能确定代理协议')
    mocks.post.mockRejectedValueOnce(refused('proxy_url', 'missing port'))
    expect(await choice.resolve()).toBe(false)
    expect(errors.value.proxy_url).toBe('missing port')
  })
})

it('has no test without an account type and leaves the address to the server', async () => {
  const { w, paste, choice } = render(null, 7)
  expect(w.find('[data-testid="proxy-test"]').exists()).toBe(false)
  await paste('h:1')
  expect(await choice.resolve()).toBe(true)
  expect(calls()).toEqual([])
})
