import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { ElMessage } from 'element-plus'
import { HubApiError } from '@subhub/web-kit'
import { apiRequest } from '@/kit'
import type { GrokAccount } from '@/api/types'
import { makeAccount } from '@/testing/accounts'
import { dialogGlobal } from '@/testing/dialogs'
import AccountAuthDialog from './AccountAuthDialog.vue'

vi.mock('@/kit', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/kit')>()),
  apiRequest: vi.fn()
}))
enableAutoUnmount(afterEach)

const request = vi.mocked(apiRequest)
const UUID = '550e8400-e29b-41d4-a716-446655440000'
const identity = { client_version: '9.9', client_identifier: 'own', user_agent: 'own/9.9' }
const saved = makeAccount({ ...identity, agent_id: UUID, auth_type: 'grok_oauth' })
const issued = { account: { id: 8, email: 'new@example.com' }, account_api_key: 'gkh_ak_issued' }

/** What the Hub answers to GET /settings; web SSO is on so that every way in is there. */
const hubSettings = {
  session_pool_size: 4,
  session_ttl_minutes: 240,
  proactive_refresh_enabled: true,
  request_compression_enabled: true,
  require_proxy: false,
  web_sso_enabled: true
}
const answers: Record<string, unknown> = {
  '/api/v1/settings': hubSettings,
  '/api/v1/oauth/grok/start': { session_id: 'o1', authorize_url: 'https://auth.x.ai/a', redirect_uri: 'http://127.0.0.1:56121/callback' },
  '/api/v1/oauth/grok/exchange': issued,
  '/api/v1/oauth/device/start': {
    session_id: 'd1',
    user_code: 'ABCD-1234',
    verification_uri_complete: 'https://accounts.x.ai/device?user_code=ABCD-1234',
    interval: 2,
    expires_in: 600
  },
  '/api/v1/oauth/device/poll': { status: 'done', ...issued },
  '/api/v1/oauth/sso/convert': issued,
  '/api/v1/accounts/import': issued
}

async function openDialog(reauthAccount: GrokAccount | null = null) {
  const wrapper = mount(AccountAuthDialog, {
    props: { visible: true, reauthAccount },
    global: dialogGlobal
  })
  await flushPromises()
  return wrapper
}

type Dialog = Awaited<ReturnType<typeof openDialog>>
const byId = (dialog: Dialog, id: string) => dialog.get(`[data-testid="${id}"]`)
/** Element Plus puts the attribute on the input itself or on its wrapper. */
const field = (dialog: Dialog, id: string) => {
  const el = byId(dialog, id)
  return ['INPUT', 'TEXTAREA'].includes(el.element.tagName) ? el : el.get('input, textarea')
}
const bodyOf = (path: string) =>
  request.mock.calls.filter(([url]) => url === path).at(-1)?.[1]?.body as Record<string, unknown>

async function submitOAuth(dialog: Dialog) {
  await field(dialog, 'oauth-team').setValue(true)
  await byId(dialog, 'oauth-start').trigger('click')
  await flushPromises()
  await field(dialog, 'oauth-callback').setValue('http://127.0.0.1:56121/callback?code=c&state=s')
  await byId(dialog, 'oauth-exchange').trigger('click')
}
async function submitDevice(dialog: Dialog) {
  await field(dialog, 'device-team').setValue(true)
  await byId(dialog, 'device-start').trigger('click')
  await vi.advanceTimersByTimeAsync(2_000)
}
async function submitSso(dialog: Dialog) {
  await field(dialog, 'sso-cookie').setValue(' sso=abc ')
  await byId(dialog, 'sso-convert').trigger('click')
}
async function submitImport(dialog: Dialog) {
  await field(dialog, 'import-access_token').setValue('at')
  await byId(dialog, 'import-submit').trigger('click')
}

const FLOWS = [
  ['oauth', submitOAuth, ['/api/v1/oauth/grok/start', '/api/v1/oauth/grok/exchange']],
  ['device', submitDevice, ['/api/v1/oauth/device/start', '/api/v1/oauth/device/poll']],
  ['sso', submitSso, ['/api/v1/oauth/sso/convert']],
  ['import', submitImport, ['/api/v1/accounts/import']]
] as const

describe('AccountAuthDialog', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    vi.spyOn(ElMessage, 'success').mockReturnValue(undefined as never)
    request.mockReset().mockImplementation(async (path) => answers[path])
  })
  afterEach(() => vi.useRealTimers())

  it.each(FLOWS)('adds an account via %s and shows its key once', async (_name, submit, paths) => {
    const dialog = await openDialog()
    await field(dialog, 'auth-name').setValue('grok-08')
    await field(dialog, 'auth-proxy').setValue('socks5://p:1')
    await submit(dialog)
    await flushPromises()
    for (const path of paths) {
      const body = bodyOf(path)
      expect(body, path).toMatchObject({ name: 'grok-08', proxy_url: 'socks5://p:1', client_version: '' })
      expect(body.agent_id, path).toMatch(/^[0-9a-f-]{36}$/)
      expect(body, path).not.toHaveProperty('account_id')
      expect(body, path).not.toHaveProperty('clear_client_identity')
    }
    expect(dialog.text()).toContain('gkh_ak_issued')
    expect(dialog.emitted('completed')).toHaveLength(1)
  })

  it.each(FLOWS)('re-authorizes via %s and drops the saved identity only on request', async (_name, submit, paths) => {
    const kept = await openDialog(saved)
    await submit(kept)
    await flushPromises()
    for (const path of paths) {
      expect(bodyOf(path), path).toMatchObject({ account_id: 7, ...identity })
      expect(bodyOf(path), path).not.toHaveProperty('clear_client_identity')
    }
    const cleared = await openDialog(saved)
    await cleared.get('.cxh-identity-presets input').setValue(true)
    await submit(cleared)
    await flushPromises()
    for (const path of paths) {
      expect(bodyOf(path), path).toMatchObject({ account_id: 7, client_version: '', clear_client_identity: true })
    }
  })

  it('sends the flow fields under their agreed names', async () => {
    await submitOAuth(await openDialog())
    await submitDevice(await openDialog())
    await submitSso(await openDialog())
    await submitImport(await openDialog())
    await flushPromises()
    expect(bodyOf('/api/v1/oauth/grok/start')).toMatchObject({ team: true })
    expect(bodyOf('/api/v1/oauth/grok/exchange')).toMatchObject({
      session_id: 'o1',
      callback_url: 'http://127.0.0.1:56121/callback?code=c&state=s'
    })
    expect(bodyOf('/api/v1/oauth/device/start')).toMatchObject({ team: true })
    expect(bodyOf('/api/v1/oauth/device/poll')).toMatchObject({ session_id: 'd1' })
    expect(bodyOf('/api/v1/oauth/sso/convert')).toMatchObject({ sso_token: 'sso=abc' })
    expect(bodyOf('/api/v1/accounts/import')).toMatchObject({ access_token: 'at', auth_type: 'import' })
  })

  it('tells that the SSO cookie is not stored and hides it', async () => {
    const dialog = await openDialog()
    expect(dialog.text()).toContain('不会落库保存')
    expect(field(dialog, 'sso-cookie').attributes('type')).toBe('password')
  })

  it('fills tokens and identity from a pasted account', async () => {
    const dialog = await openDialog()
    await field(dialog, 'import-json').setValue(
      JSON.stringify({ access_token: 'at', refresh_token: 'rt', expires_at: 1_900_000_000, agent_id: UUID, ...identity })
    )
    expect((field(dialog, 'agent-id').element as HTMLInputElement).value).toBe(UUID)
    await byId(dialog, 'import-submit').trigger('click')
    expect(bodyOf('/api/v1/accounts/import')).toMatchObject({
      access_token: 'at',
      refresh_token: 'rt',
      expires_at: 1_900_000_000,
      agent_id: UUID,
      ...identity
    })
    // The expiry belongs to the pasted token, not to one typed afterwards.
    const second = await openDialog()
    await field(second, 'import-json').setValue(JSON.stringify({ access_token: 'at', expires_at: 1_900_000_000 }))
    await field(second, 'import-access_token').setValue('other')
    await byId(second, 'import-submit').trigger('click')
    expect(bodyOf('/api/v1/accounts/import')).toMatchObject({ access_token: 'other', expires_at: undefined })
  })

  it('blocks every way in while the agent id is invalid', async () => {
    const dialog = await openDialog()
    const agent = field(dialog, 'agent-id')
    await agent.setValue('nope')
    for (const id of ['oauth-start', 'device-start', 'import-submit']) {
      expect(byId(dialog, id).attributes('disabled'), id).toBeDefined()
    }
    await byId(dialog, 'btn-random-agent-id').trigger('click')
    expect((agent.element as HTMLInputElement).value).toMatch(/^[0-9a-f]{8}-/)
    expect(byId(dialog, 'oauth-start').attributes('disabled')).toBeUndefined()
  })

  it('forgets the issued key however the dialog is closed', async () => {
    const dialog = await openDialog()
    await submitImport(dialog)
    await flushPromises()
    expect(dialog.html()).toContain('gkh_ak_issued')
    await dialog.setProps({ visible: false })
    expect(dialog.html()).not.toContain('gkh_ak_issued')
  })

  it('starts the next account with a new agent id', async () => {
    const dialog = await openDialog()
    const agentId = () => (field(dialog, 'agent-id').element as HTMLInputElement).value
    const first = agentId()
    await submitImport(dialog)
    await flushPromises()
    await dialog.findAll('.el-dialog__footer button')[0].trigger('click')
    expect(agentId()).toMatch(/^[0-9a-f-]{36}$/)
    expect(agentId()).not.toBe(first)
    expect(dialog.text()).not.toContain('gkh_ak_issued')
  })
})

describe('web SSO', () => {
  const sso = makeAccount({ auth_type: 'grok_sso' })
  const labels = (dialog: Dialog) => dialog.findAll('.el-tabs__item').map((tab) => tab.text())
  const active = (dialog: Dialog) => dialog.get('.el-tabs__item.is-active').text()
  let settings: () => Promise<unknown>

  beforeEach(() => {
    request.mockReset().mockImplementation(async (path) => (path === '/api/v1/settings' ? settings() : answers[path]))
  })

  it.each([
    ['is off', async () => ({ ...hubSettings, web_sso_enabled: false })],
    ['is unknown', () => Promise.reject(new Error('down'))]
  ])('is hidden while the setting %s, also for an account added with it', async (_name, answer) => {
    settings = answer
    for (const account of [null, sso]) {
      const dialog = await openDialog(account)
      expect(labels(dialog)).toHaveLength(3)
      expect(labels(dialog).join()).not.toContain('SSO')
      expect(dialog.find('[data-testid="sso-cookie"]').exists()).toBe(false)
      expect(active(dialog)).toBe(labels(dialog)[0])
    }
  })

  it('is offered once the setting allows it, and chosen for an account added with it', async () => {
    settings = async () => hubSettings
    const fresh = await openDialog()
    expect(labels(fresh)).toHaveLength(4)
    expect(active(fresh)).toBe(labels(fresh)[0])
    expect(active(await openDialog(sso))).toContain('SSO')
  })

  it('leaves the tab picked while the settings were loading', async () => {
    let answer!: (value: unknown) => void
    settings = () => new Promise((resolve) => (answer = resolve))
    const dialog = await openDialog(sso)
    await dialog.findAll('.el-tabs__item')[1].trigger('click')
    answer(hubSettings)
    await flushPromises()
    expect(labels(dialog)).toHaveLength(4)
    expect(active(dialog)).toBe(labels(dialog)[1])
  })
})

describe('device code polling', () => {
  const polls = () => request.mock.calls.filter(([url]) => url.endsWith('/poll')).length
  let poll: () => Promise<unknown>

  beforeEach(() => {
    vi.useFakeTimers()
    vi.spyOn(ElMessage, 'success').mockReturnValue(undefined as never)
    poll = async () => ({ status: 'pending' })
    request.mockReset().mockImplementation(async (path) => (path.endsWith('/poll') ? poll() : answers[path]))
  })
  afterEach(() => vi.useRealTimers())

  it('follows the interval and goes on while another tab is open', async () => {
    const dialog = await openDialog()
    await submitDevice(dialog)
    expect(polls()).toBe(1)
    expect(byId(dialog, 'device-code').text()).toBe('ABCD-1234')
    expect(byId(dialog, 'device-url').text()).toContain('user_code=ABCD-1234')
    await dialog.findAll('.el-tabs__item')[0].trigger('click')
    poll = async () => ({ status: 'pending', interval: 10 })
    await vi.advanceTimersByTimeAsync(2_000)
    expect(polls()).toBe(2)
    await vi.advanceTimersByTimeAsync(9_000)
    expect(polls()).toBe(2)
    await vi.advanceTimersByTimeAsync(1_000)
    expect(polls()).toBe(3)
  })

  it('stops for good when the dialog closes, also while an answer is pending', async () => {
    const dialog = await openDialog()
    let answer!: (value: unknown) => void
    poll = () => new Promise((resolve) => (answer = resolve))
    await submitDevice(dialog)
    await dialog.setProps({ visible: false })
    answer({ status: 'done', ...issued })
    await vi.advanceTimersByTimeAsync(60_000)
    expect(polls()).toBe(1)
    expect(dialog.emitted('completed')).toBeUndefined()
  })

  it.each([
    ['the Hub says so', async () => ({ status: 'expired' })],
    ['the session is gone', () => Promise.reject(new HubApiError('session_expired', 'gone', 400))]
  ])('shows an expired code when %s', async (_name, answer) => {
    poll = answer
    const dialog = await openDialog()
    await submitDevice(dialog)
    await vi.advanceTimersByTimeAsync(30_000)
    expect(polls()).toBe(1)
    expect(dialog.text()).toContain('设备码已过期')
  })

  it('gives up at once on a refusal and after repeated outages', async () => {
    poll = () => Promise.reject(new HubApiError('access_denied', 'denied by user', 403))
    const refused = await openDialog()
    await submitDevice(refused)
    expect(refused.text()).toContain('denied by user')

    request.mockClear()
    poll = () => Promise.reject(new HubApiError('upstream_unavailable', 'no route', 502))
    const outage = await openDialog()
    await submitDevice(outage)
    expect(outage.find('[data-testid="device-waiting"]').exists()).toBe(true)
    await vi.advanceTimersByTimeAsync(60_000)
    expect(polls()).toBe(4)
    expect(outage.text()).toContain('no route')
  })
})
