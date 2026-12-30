import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import ElementPlus, { ElMessage, ElSelect } from 'element-plus'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { Component } from 'vue'
import { normalizeAccount } from '@/api/hub'
import { kit } from '@/kit'
import { HttpFailure, accountDto, mockHub } from '@/testing/fixtures'
import AccountAuthDialog from './AccountAuthDialog.vue'
import AccountEditDialog from './AccountEditDialog.vue'
import AccountTestDialog from './AccountTestDialog.vue'

enableAutoUnmount(afterEach)

const account = normalizeAccount(accountDto({ id: 7, name: 'ops-7' }))
const reachable = {
  ok: true,
  verdict: 'reachable',
  hub: 'antigravity-hub',
  helper: 'agy',
  target: 'https://daily-cloudcode-pa.googleapis.com',
  proxy_display: 'socks5://198.51.100.9:1080',
  status_code: 200,
  latency_ms: 1321,
  message: 'official Google Antigravity upstream reachable via agy / 经 agy 实测 Google Antigravity 官方上游可达'
}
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

  it('tests the typed proxy, else the saved one, and forgets the result once the address changes', async () => {
    const calls = mockHub({ 'POST /api/v1/proxies/test': reachable })
    const { wrapper, get, click } = await open(AccountAuthDialog)
    await click('proxy-test-button')
    await get('input-proxy').setValue(' socks5://198.51.100.9:1080 ')
    await click('proxy-test-button')
    expect(calls.map((call) => call.body)).toEqual([{ account_id: 7 }, { proxy_url: 'socks5://198.51.100.9:1080' }])
    for (const part of ['1321 ms', 'HTTP 200', 'agy', '官方上游可达']) expect(get('proxy-test-result').text()).toContain(part)
    await get('input-proxy').setValue('http://198.51.100.8:80')
    expect(wrapper.find('[data-testid="proxy-test-result"]').exists()).toBe(false)

    await wrapper.get('[data-testid="check-clear-proxy"] input').setValue(true)
    expect(get('proxy-test-button').attributes('disabled')).toBeDefined()
  })

  it('has nothing to test for a new account without an address', async () => {
    const { get } = await open(AccountAuthDialog, null)
    expect(get('proxy-test-button').attributes('disabled')).toBeDefined()
    await get('input-proxy').setValue('http://198.51.100.9:80')
    expect(get('proxy-test-button').attributes('disabled')).toBeUndefined()
  })

  it.each([
    ['edge_blocked', 403, 'proxy_challenge_403'],
    ['proxy_error', 407, 'proxy_auth_required']
  ])('shows a proxy with the verdict %s as not working', async (verdict, status_code, error_code) => {
    mockHub({ 'POST /api/v1/proxies/test': { ...reachable, ok: false, verdict, status_code, error_code, message: 'It failed / 没有成功' } })
    const { get, click } = await open(AccountAuthDialog)
    await click('proxy-test-button')
    for (const part of [error_code, `HTTP ${status_code}`, '没有成功']) expect(get('proxy-test-result').text()).toContain(part)
    expect(get('proxy-test-result').classes()).not.toContain('el-alert--success')
  })

  it('says why a test could not run', async () => {
    mockHub({
      'POST /api/v1/proxies/test': () => {
        throw new HttpFailure(503, 'local_bridge_unavailable', 'The agy CLI binary is unavailable / 未找到可执行的 agy 程序')
      }
    })
    const { get, click } = await open(AccountAuthDialog)
    await click('proxy-test-button')
    expect(get('proxy-test-result').text()).toContain('未找到可执行的 agy 程序')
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

  it('tests the proxy that would be in use after saving', async () => {
    const calls = mockHub({ 'POST /api/v1/proxies/test': reachable })
    const { wrapper, get, click } = await open(AccountEditDialog)
    await click('proxy-test-button')
    await wrapper.get('input[type="radio"][value="replace"]').setValue(true)
    expect(get('proxy-test-button').attributes('disabled')).toBeDefined()
    await get('input-proxy').setValue('http://198.51.100.9:80')
    await click('proxy-test-button')
    expect(calls.map((call) => call.body)).toEqual([{ account_id: 7 }, { proxy_url: 'http://198.51.100.9:80' }])
    await wrapper.get('input[type="radio"][value="clear"]').setValue(true)
    expect(get('proxy-test-button').attributes('disabled')).toBeDefined()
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
