import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import ElementPlus, { ElAlert } from 'element-plus'
import { HubApiError } from '../api/createClient'
import type { ProxyTestInput, ProxyTestResult } from '../api/types'
import { kit } from '../testing/kit'
import ProxyTestBox from './ProxyTestBox.vue'

const testFn = vi.fn<(input: ProxyTestInput) => Promise<ProxyTestResult>>()
const reachable: ProxyTestResult = {
  ok: true, verdict: 'reachable', helper: 'acme-cli', target: 'https://upstream.example/v1', status_code: 401, latency_ms: 321, proxy_display: 'http://u***@h:1'
}

function render(props: Partial<InstanceType<typeof ProxyTestBox>['$props']>) {
  const w = mount(ProxyTestBox, { props: { testFn, ...props }, global: { plugins: [ElementPlus, kit] } })
  const button = () => w.get('[data-testid="proxy-test-button"]')
  const run = async () => {
    await button().trigger('click')
    await flushPromises()
  }
  const shown = () => w.find('[data-testid="proxy-test-result"]')
  const tone = () => w.getComponent(ElAlert).props('type')
  return { w, button, run, shown, tone }
}

describe('ProxyTestBox', () => {
  beforeEach(() => {
    testFn.mockReset().mockResolvedValue(reachable)
    kit.preferences.setLocale('zh')
  })
  afterEach(() => kit.preferences.setLocale('zh'))

  it.each<[string, object, ProxyTestInput | null]>([
    ['nothing', {}, null],
    ['blanks', { proxyUrl: '  ' }, null],
    ['an address', { proxyUrl: ' http://h:1 ' }, { proxy_url: 'http://h:1' }],
    ['an address before the saved proxy', { proxyUrl: 'http://h:1', accountId: 7, hasSavedProxy: true }, { proxy_url: 'http://h:1' }],
    ['an address while the saved one is removed', { proxyUrl: 'http://h:1', accountId: 7, hasSavedProxy: true, clearProxy: true }, { proxy_url: 'http://h:1' }],
    ['the saved proxy', { accountId: 7, hasSavedProxy: true }, { account_id: 7 }],
    ['a saved proxy being removed', { accountId: 7, hasSavedProxy: true, clearProxy: true }, null],
    ['an account without a proxy', { accountId: 7 }, null],
    ['a disabled box', { proxyUrl: 'http://h:1', disabled: true }, null]
  ])('tests %s', async (_name, props, sent) => {
    const { button, run } = render(props)
    expect(button().attributes('disabled') === undefined).toBe(!!sent)
    await run()
    expect(testFn.mock.calls).toEqual(sent ? [[sent]] : [])
  })

  it('says why it cannot test without a proxy', () => {
    const { w, button } = render({})
    expect(button().attributes('title')).toContain('请先填写代理地址')
    expect(w.get('[data-testid="proxy-test-hint"]').text()).toContain('请先填写代理地址')
  })

  it('shows what was reached, by what and how fast', async () => {
    const { run, shown, tone } = render({ proxyUrl: 'http://h:1' })
    await run()
    expect(tone()).toBe('success')
    for (const text of ['已连通上游', 'acme-cli', 'https://upstream.example/v1', 'HTTP 401', '321 ms', 'http://u***@h:1']) expect(shown().text()).toContain(text)
  })

  it.each<[ProxyTestResult['verdict'], string, string]>([
    ['edge_blocked', 'warning', 'Cloudflare / WAF'],
    ['proxy_error', 'error', '代理不可用'],
    ['upstream_error', 'error', '上游没有返回有效响应'],
    ['invalid_proxy', 'error', '代理地址无效'],
    ['reachable', 'error', '上游没有返回有效响应']
  ])('explains %s', async (verdict, type, text) => {
    testFn.mockResolvedValue({ ok: false, verdict, status_code: 403, latency_ms: 5, error_code: 'some_code', message: 'refused / 被拒绝' })
    const { run, shown, tone } = render({ proxyUrl: 'http://h:1' })
    await run()
    expect(tone()).toBe(type)
    for (const part of [text, '被拒绝', 'some_code', 'HTTP 403', '5 ms']) expect(shown().text()).toContain(part)
    expect(shown().text()).not.toContain('refused')
  })

  it.each([
    [new HubApiError('invalid_proxy', 'bad port', 400), '代理地址无效', 'bad port'],
    [new HubApiError('proxy_test_not_configured', 'not configured', 501), '代理测试未能执行', 'not configured'],
    [new Error('offline'), '代理测试未能执行', 'offline']
  ])('shows a test that did not run: %s', async (error, title, message) => {
    testFn.mockRejectedValue(error)
    const { run, shown, tone, button } = render({ proxyUrl: 'http://h:1' })
    await run()
    expect(tone()).toBe('error')
    expect(shown().text()).toContain(title)
    expect(shown().text()).toContain(message)
    expect(button().attributes('disabled')).toBeUndefined()
  })

  it.each([{ proxyUrl: 'http://h:2' }, { accountId: 8 }, { clearProxy: true }])('forgets the result when %o changes', async (change) => {
    const { w, run, shown } = render({ proxyUrl: 'http://h:1', accountId: 7 })
    await run()
    expect(shown().exists()).toBe(true)
    await w.setProps(change)
    expect(shown().exists()).toBe(false)
  })

  it('drops the late answer about a proxy that was changed meanwhile', async () => {
    let finish = (_r: ProxyTestResult) => {}
    testFn.mockReturnValueOnce(new Promise((resolve) => (finish = resolve)))
    const { w, run, shown } = render({ proxyUrl: 'http://h:1' })
    await run()
    await w.setProps({ proxyUrl: 'http://h:2' })
    finish(reachable)
    await flushPromises()
    expect(shown().exists()).toBe(false)
    await run()
    expect(testFn).toHaveBeenLastCalledWith({ proxy_url: 'http://h:2' })
    expect(shown().exists()).toBe(true)
  })

  it('has English copy', async () => {
    kit.preferences.setLocale('en')
    testFn.mockResolvedValue({ ok: false, verdict: 'edge_blocked', status_code: 403, latency_ms: 5 })
    const { button, run, shown } = render({ proxyUrl: 'http://h:1' })
    expect(button().text()).toBe('Test Proxy')
    await run()
    expect(shown().text()).toContain('Cloudflare / WAF challenge blocks its exit IP (HTML 403)')
  })
})
