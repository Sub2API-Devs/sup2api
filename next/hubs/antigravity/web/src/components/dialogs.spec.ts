import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import ElementPlus, { ElMessage, ElSelect } from 'element-plus'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { Component } from 'vue'
import { normalizeAccount } from '@/api/hub'
import { kit } from '@/kit'
import { HttpFailure, accountDto, egressDto, mockHub } from '@/testing/fixtures'
import AccountAuthDialog from './AccountAuthDialog.vue'
import AccountEditDialog from './AccountEditDialog.vue'
import AccountTestDialog from './AccountTestDialog.vue'

enableAutoUnmount(afterEach)

const account = normalizeAccount(accountDto({ id: 7, name: 'ops-7' }))
const VERIFY_URL = 'https://accounts.google.com/signin/continue?plt=x'

async function open(dialog: Component, target: typeof account | null = account) {
  const wrapper = mount(dialog, {
    props: { visible: true, account: target },
    global: { plugins: [ElementPlus], stubs: { transition: true } }
  })
  await flushPromises()
  const get = (id: string) => wrapper.get(`[data-testid="${id}"]`)
  const click = async (id: string) => {
    await get(id).trigger('click')
    await flushPromises()
  }
  return { wrapper, get, click }
}

beforeEach(() => {
  for (const kind of ['success', 'warning', 'error'] as const) vi.spyOn(ElMessage, kind).mockReturnValue(undefined as never)
})

describe('AccountAuthDialog', () => {
  const started = {
    session_id: 'sess-1',
    authorize_url: 'https://accounts.google.com/o/oauth2/v2/auth?client_id=x',
    redirect_uri: 'https://antigravity.google/oauth-callback',
    expires_in: 600
  }
  const done = { account: accountDto({ id: 7 }), account_api_key: 'agh_ak_full_key' }

  it('authorizes a new account through Google and shows its key', async () => {
    const calls = mockHub({ 'POST /api/v1/oauth/google/start': started, 'POST /api/v1/oauth/google/exchange': done })
    const { wrapper, get, click } = await open(AccountAuthDialog, null)
    await get('input-name').setValue(' new ')
    await get('input-proxy').setValue('socks5h://198.51.100.10:1080')
    await click('btn-oauth-start')
    expect(wrapper.get('a[target="_blank"]').attributes('href')).toBe(started.authorize_url)
    expect(wrapper.text()).toContain('https://antigravity.google/oauth-callback')
    expect(wrapper.text()).toContain('链接 10 分钟内有效')

    expect(get('btn-oauth-finish').attributes('disabled')).toBeDefined()
    await get('input-callback').setValue('https://antigravity.google/oauth-callback?error=access_denied')
    expect(get('callback-warning').text()).toContain('授权被拒绝')
    await get('input-callback').setValue('https://antigravity.google/oauth-callback?state=s&code=4/0A')
    await click('btn-oauth-finish')

    const common = { name: 'new', proxy_url: 'socks5h://198.51.100.10:1080' }
    expect(calls.map((call) => call.body)).toEqual([
      common,
      { ...common, session_id: 'sess-1', callback_url: 'https://antigravity.google/oauth-callback?state=s&code=4/0A' }
    ])
    expect(get('auth-result').text()).toContain('agh_ak_full_key')
    expect(get('auth-result').text()).toContain('Google AI Ultra')
    expect(wrapper.emitted('completed')).toHaveLength(1)
  })

  it('copies the issued key', async () => {
    const execCommand = vi.fn(() => true)
    Object.defineProperty(document, 'execCommand', { value: execCommand, configurable: true })
    mockHub({ 'POST /api/v1/accounts/import': done })
    const { wrapper, get, click } = await open(AccountAuthDialog, null)
    await get('input-import').setValue('1//0gExample')
    await click('btn-import')
    await wrapper.get('.cxh-key-row button').trigger('click')
    await flushPromises()
    expect(ElMessage.success).toHaveBeenLastCalledWith('已复制 单号 API Key')
  })

  it('does not offer an authorization link that is not https', async () => {
    mockHub({ 'POST /api/v1/oauth/google/start': { ...started, authorize_url: 'http://accounts.google.com/' } })
    const { wrapper, click } = await open(AccountAuthDialog, null)
    await click('btn-oauth-start')
    expect(wrapper.find('a[target="_blank"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="unsafe-link"]').exists()).toBe(true)
  })

  it.each(['1//0gExample', '{"refresh_token":"1//0gExample"}'])('imports %s', async (raw) => {
    const calls = mockHub({ 'POST /api/v1/accounts/import': done })
    const { get, click } = await open(AccountAuthDialog, null)
    expect(get('btn-import').attributes('disabled')).toBeDefined()
    await get('input-import').setValue(` ${raw}\n`)
    await click('btn-import')
    expect(calls).toMatchObject([{ path: '/api/v1/accounts/import', body: { raw_input: raw } }])
    expect(get('auth-result').text()).toContain('agh_ak_full_key')
  })

  it('forgets the issued key however the dialog is closed', async () => {
    mockHub({ 'POST /api/v1/accounts/import': done })
    const { wrapper, get, click } = await open(AccountAuthDialog, null)
    await get('input-import').setValue('1//0gExample')
    await click('btn-import')
    expect(wrapper.html()).toContain('agh_ak_full_key')
    await wrapper.setProps({ visible: false })
    expect(wrapper.html()).not.toContain('agh_ak_full_key')
  })

  it('stops a cut-off JSON before it is sent', async () => {
    const { get } = await open(AccountAuthDialog, null)
    await get('input-import').setValue('{"refresh_token":"1//0g')
    expect(get('import-warning').text()).toContain('JSON 格式不正确')
    expect(get('btn-import').attributes('disabled')).toBeDefined()
  })

  it('points to the verification page when the imported account still needs it', async () => {
    mockHub({ 'POST /api/v1/accounts/import': { ...done, account: accountDto({ verify_url: VERIFY_URL }) } })
    const { get, click } = await open(AccountAuthDialog, null)
    await get('input-import').setValue('1//0gExample')
    await click('btn-import')
    expect(get('auth-result').text()).toContain('agh_ak_full_key')
    expect(get('auth-result').get('a').attributes('href')).toBe(VERIFY_URL)
  })

  it('re-authorizes the same account and can drop its proxy', async () => {
    const calls = mockHub({ 'POST /api/v1/accounts/import': done })
    const { wrapper, get, click } = await open(AccountAuthDialog)
    expect(wrapper.text()).toContain('重新授权 ops-7')
    await get('input-proxy').setValue('http://198.51.100.9:80')
    await wrapper.get('[data-testid="check-clear-proxy"] input').setValue(true)
    await get('input-import').setValue('1//0gExample')
    await click('btn-import')
    expect(calls[0].body).toEqual({ account_id: 7, name: 'ops-7', clear_proxy: true, raw_input: '1//0gExample' })
    expect(get('auth-result').text()).toContain('单号 API Key 保持不变')
    expect(wrapper.find('[data-testid="btn-add-another"]').exists()).toBe(false)
  })

  it('checks a proxy first and forgets the result once the address changes', async () => {
    const calls = mockHub({
      'POST /api/v1/proxies/test': {
        ok: true,
        status: 'ok',
        status_code: 200,
        latency_ms: 1321,
        egress: egressDto({ ip: '', country: '', region: '', city: '', org: '', asn_kind: 'idc', asn_risk: 'high', subnet_peers: [2] })
      }
    })
    const { wrapper, get, click } = await open(AccountAuthDialog)
    await click('btn-precheck')
    expect(calls).toHaveLength(0)
    await get('input-proxy').setValue('http://198.51.100.9:80')
    await click('btn-precheck')
    expect(calls[0].body).toEqual({ proxy_url: 'http://198.51.100.9:80', account_id: 7 })
    expect(get('precheck-report').text()).toContain('耗时 1321 ms')
    expect(get('precheck-report').text()).toContain('数据中心机房 · 高风险')
    expect(get('precheck-report').text()).toContain('同 /24 网段：#2')
    await get('input-proxy').setValue('http://198.51.100.8:80')
    expect(wrapper.find('[data-testid="precheck-report"]').exists()).toBe(false)
  })
})

describe('ProxyField', () => {
  it('shows no result when the proxy does not work', async () => {
    mockHub({
      'POST /api/v1/proxies/test': () => {
        throw new HttpFailure(502, 'proxy_unreachable', 'The proxy did not answer / 代理无法连接')
      }
    })
    const { wrapper, get, click } = await open(AccountAuthDialog)
    await get('input-proxy').setValue('http://198.51.100.9:80')
    await click('btn-precheck')
    expect(wrapper.find('[data-testid="precheck-report"]').exists()).toBe(false)
    expect(ElMessage.error).toHaveBeenCalled()
  })
})

describe('AccountTestDialog', () => {
  const PATH = 'POST /api/v1/accounts/7/test'
  const passed = { ok: true, status: 'ok', status_code: 200, transport: 'acp', model: 'm', response_model: 'gemini-x', latency_ms: 85, output_text: 'OK', input_tokens: 4, output_tokens: 2 }

  it('shows latency, transport and reply of a passed test and that notices were cleared', async () => {
    const calls = mockHub({ [PATH]: passed })
    const { wrapper, get, click } = await open(AccountTestDialog, { ...account, verify_url: VERIFY_URL })
    await click('btn-run-test')
    expect(calls[0].body).toEqual({ model: 'gemini-2.5-flash', prompt: 'Reply with OK' })
    expect(get('test-ok').text()).toContain('验证与异常提示已清除')
    expect(get('metric-latency').text()).toContain('85 ms')
    expect(get('metric-transport').text()).toContain('ACP')
    expect(get('metric-tokens').text()).toContain('4 / 2')
    expect(get('test-reply').text()).toBe('OK')
    expect(wrapper.emitted('completed')).toHaveLength(1)
  })

  it('sends a typed model and prompt', async () => {
    const calls = mockHub({ [PATH]: passed })
    const { wrapper, get, click } = await open(AccountTestDialog)
    const select = wrapper.getComponent(ElSelect)
    expect(select.findAllComponents({ name: 'ElOption' }).map((option) => option.props('value'))).toEqual([
      'gemini-2.5-flash',
      'gemini-4-carbon-high',
      'claude-sonnet-5-5'
    ])
    select.vm.$emit('update:modelValue', 'my-model')
    await get('input-prompt').setValue('hi')
    await click('btn-run-test')
    expect(calls[0].body).toEqual({ model: 'my-model', prompt: 'hi' })
    expect(get('metric-transport').text()).toContain('ACP')
  })

  it('offers the latest verification page when the account still needs it', async () => {
    mockHub({
      [PATH]: { ok: false, status: 'error', status_code: 403, transport: 'acp', latency_ms: 40, error_code: 'verification_required', message: 'Verify the account / 请验证账号', verify_url: VERIFY_URL, appeal_url: '' }
    })
    const { wrapper, get, click } = await open(AccountTestDialog)
    await click('btn-run-test')
    const failed = get('test-failed')
    for (const part of ['HTTP 403', 'verification_required', '请验证账号']) expect(failed.text()).toContain(part)
    expect(failed.get('a').attributes('href')).toBe(VERIFY_URL)
    expect(wrapper.emitted('completed')).toHaveLength(1)

    kit.preferences.setLocale('en')
    await flushPromises()
    expect(failed.text()).toContain('Verify the account')
  })

  it('reports a request that failed altogether', async () => {
    mockHub({
      [PATH]: () => {
        throw new HttpFailure(500, 'internal', 'broken / 服务异常')
      }
    })
    const { get, click } = await open(AccountTestDialog)
    await click('btn-run-test')
    expect(get('test-failed').text()).toContain('服务异常')
  })

  it('drops the answer of a test the user closed', async () => {
    let answer: (value: unknown) => void = () => undefined
    mockHub({ [PATH]: () => new Promise((resolve) => (answer = resolve)) })
    const { wrapper, click } = await open(AccountTestDialog)
    await click('btn-run-test')
    await wrapper.setProps({ visible: false })
    answer(passed)
    await flushPromises()
    await wrapper.setProps({ visible: true })
    await flushPromises()
    expect(wrapper.find('[data-testid="test-ok"]').exists()).toBe(false)
    expect(wrapper.emitted('completed')).toHaveLength(1)
  })
})

describe('AccountEditDialog', () => {
  it.each([
    ['keep', undefined, { name: 'renamed' }],
    ['replace', 'http://198.51.100.9:80', { name: 'renamed', proxy_url: 'http://198.51.100.9:80' }],
    ['clear', undefined, { name: 'renamed', clear_proxy: true }]
  ])('saves the name and can %s the proxy', async (mode, proxy, body) => {
    const calls = mockHub({ 'PATCH /api/v1/accounts/7': accountDto({ id: 7 }) })
    const { wrapper, get, click } = await open(AccountEditDialog)
    await get('input-edit-name').setValue('renamed')
    await wrapper.get(`input[type="radio"][value="${mode}"]`).setValue(true)
    if (proxy) await get('input-proxy').setValue(proxy)
    await click('btn-edit-save')
    expect(calls).toMatchObject([{ method: 'PATCH', path: '/api/v1/accounts/7' }])
    expect(calls[0].body).toEqual(body)
    expect(wrapper.emitted('saved')).toHaveLength(1)
  })

  it('sends nothing that was not changed', async () => {
    const calls = mockHub({ 'PATCH /api/v1/accounts/7': accountDto({ id: 7 }) })
    const { wrapper, click } = await open(AccountEditDialog)
    await click('btn-edit-save')
    expect(calls).toEqual([])
    expect(wrapper.emitted('saved')).toHaveLength(1)
    await wrapper.setProps({ visible: false })
    await wrapper.setProps({ visible: true })
    await wrapper.get('input[type="radio"][value="clear"]').setValue(true)
    await click('btn-edit-save')
    expect(calls.map((call) => call.body)).toEqual([{ clear_proxy: true }])
  })

  it('does not replace the proxy with nothing', async () => {
    const calls = mockHub({})
    const { wrapper, click } = await open(AccountEditDialog)
    await wrapper.get('input[type="radio"][value="replace"]').setValue(true)
    await click('btn-edit-save')
    expect(calls).toHaveLength(0)
    expect(ElMessage.warning).toHaveBeenCalledWith('请填写新的代理地址')
  })
})
