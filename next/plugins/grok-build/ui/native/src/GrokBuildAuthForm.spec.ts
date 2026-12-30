import { afterEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { ref } from 'vue'
import { cleanup } from '@sub2api/ui/testing'
import { ApiError, type PluginHost } from '@sub2api/host'
import { PROXY_TICKET_HEADER } from '@subhub/plugin-ui'
import GrokBuildAuthForm from './GrokBuildAuthForm.vue'
import { accountIssues, setHost } from './host'
import { UUID } from './settings'

const AGENT = '550e8400-e29b-41d4-a716-446655440000'
const KEY = { account_api_key: 'gkh_ak_new', remote_account_id: 12 }
const THIN = { account_api_key: '******', remote_account_id: 5 }
const LEGACY = { access_token: '******', refresh_token: '******', email: 'old@x.ai', agent_id: AGENT, user_agent: 'own/1' }
const REMOTE = { remote_account_id: 5, email: 'dev@x.ai', agent_id: AGENT, base_url: '', client_version: '1.0.45', client_identifier: '', user_agent: 'hub/1' }

type Routes = Record<string, (body: Record<string, unknown>) => unknown>
const mounted: VueWrapper[] = []

/** The form in an editor that keeps its v-model, with `routes` answering the plugin's calls. */
function open(type: string, props: Record<string, unknown>, routes: Routes = {}) {
  const post = vi.fn(async (path: string, body: Record<string, unknown>, _opts?: unknown) => {
    if (path === '/issue/summary' && !routes[path]) return { accounts: {} }
    if (!routes[path]) throw new Error(`unexpected call of ${path}`)
    return routes[path](body)
  })
  setHost({
    t: (k: string) => k,
    i18n: { locale: ref('en'), t: (k: string) => k },
    can: () => true,
    pluginApi: { post },
  } as unknown as PluginHost)
  const w: VueWrapper = mount(GrokBuildAuthForm, {
    props: {
      accountType: { plugin_key: 'grok_build', type },
      'onUpdate:modelValue': (modelValue: Record<string, unknown>) => w.setProps({ modelValue }),
      ...props,
    } as never,
  })
  mounted.push(w)
  const get = (id: string) => w.get(`[data-testid="grok-build-${id}"]`)
  return {
    w,
    post,
    get,
    has: (id: string) => w.find(`[data-testid="grok-build-${id}"]`).exists(),
    click: async (id: string) => {
      await get(id).trigger('click')
      await flushPromises()
    },
    pick: (value: string) => w.get(`[data-testid="grok-build-method"] input[value="${value}"]`).setValue(true),
    model: () => w.props('modelValue' as never) as Record<string, unknown>,
    validate: () => (w.vm as unknown as { validate: () => boolean }).validate(),
  }
}
const edit = (credentials: Record<string, unknown>, type = 'grok_sso') => ({
  mode: 'edit',
  account: { id: 9, type, credentials },
  modelValue: { ...credentials },
})

afterEach(() => {
  mounted.splice(0).forEach((w) => w.unmount())
  vi.useRealTimers()
  accountIssues.clear()
  setHost(null)
  cleanup()
})

describe('creating an account', () => {
  it('submits the key of the hub and only the parameters that were edited', async () => {
    const f = open('grok_sso', { modelValue: {}, proxyTicket: async () => 'ticket-1' }, {
      '/auth/sso/convert': () => ({ credentials: KEY, account: { remote_account_id: 12, email: 'dev@x.ai' } }),
    })
    expect(f.w.emitted('update:modelValue')).toBeUndefined()
    expect(f.validate()).toBe(false)
    await f.get('client-version').setValue('1.0.99')
    expect(f.get('sso-notice').text()).toBe('auth.ssoOffByDefault')
    await f.get('sso-input').setValue(' sso=cookie ')
    await f.click('sso-convert')
    expect(f.post).toHaveBeenCalledWith(
      '/auth/sso/convert',
      { sso_token: 'sso=cookie', client_version: '1.0.99' },
      { headers: { [PROXY_TICKET_HEADER]: 'ticket-1' } }
    )
    expect(f.model()).toEqual({ ...KEY, client_version: '1.0.99' })
    expect(f.get('authorized').text()).toContain('dev@x.ai')
    expect(f.validate()).toBe(true)

    // Once more before saving is about the same account of the hub.
    await f.click('reauthorize')
    await f.get('sso-input').setValue('sso=again')
    await f.click('sso-convert')
    expect(f.post.mock.calls[1][1]).toEqual({ ...KEY, sso_token: 'sso=again', client_version: '1.0.99' })
  })

  it('checks and generates the agent id', async () => {
    const f = open('grok_sso', { modelValue: KEY })
    await f.get('agent-id').setValue('nope')
    expect(f.w.text()).toContain('auth.agentIdInvalid')
    for (const id of [AGENT, '6ba7b812-9dad-51d1-80b4-00c04fd430c8']) {
      await f.get('agent-id').setValue(id)
      expect(f.w.text()).not.toContain('auth.agentIdInvalid')
    }
    await f.click('agent-id-regenerate')
    expect(String(f.model().agent_id)).toMatch(UUID)
    expect(String(f.model().agent_id)[14]).toBe('5')
  })

  it('binds an account by its key and refuses a management key', async () => {
    const f = open('grok_oauth', { modelValue: {} }, { '/auth/key/verify': () => ({ credentials: KEY, account: REMOTE }) })
    await f.pick('key')
    await f.get('key-input').setValue('gkh_adm_x')
    await f.click('key-verify')
    expect(f.post).not.toHaveBeenCalled()
    expect(f.w.text()).toContain('auth.accountApiKeyInvalid')
    await f.get('key-input').setValue('gkh_ak_new')
    await f.click('key-verify')
    expect(f.model()).toEqual(KEY)
    expect((f.get('user-agent').element as HTMLInputElement).value).toBe('hub/1')
  })

  it('finishes OAuth with the pasted callback', async () => {
    const f = open('grok_oauth', { modelValue: {} }, {
      '/auth/oauth/start': () => ({ session_id: 's', authorize_url: 'https://auth.x.ai/a' }),
      '/auth/oauth/exchange': () => ({ credentials: KEY }),
    })
    await f.get('oauth-team').setValue(true)
    await f.click('oauth-start')
    expect(f.post).toHaveBeenCalledWith('/auth/oauth/start', { team: true })
    expect(f.get('oauth-open').attributes('href')).toBe('https://auth.x.ai/a')
    await f.get('oauth-callback').setValue('http://127.0.0.1:56121/callback?code=c&state=s')
    await f.click('oauth-complete')
    expect(f.model()).toEqual(KEY)
  })

  it('polls a device code until it is approved, and says when it was denied', async () => {
    vi.useFakeTimers()
    const answers: unknown[] = [{ status: 'pending', interval: 1 }, { status: 'done', credentials: KEY }]
    const f = open('grok_device', { modelValue: {} }, {
      '/auth/device/start': () => ({ session_id: 'd', user_code: 'AB-CD', verification_uri: 'https://x.ai/device', interval: 1, expires_in: 600 }),
      '/auth/device/poll': () => answers.shift() ?? { status: 'denied', message: 'denied / 已拒绝' },
    })
    await f.click('device-start')
    expect(f.get('device-code').text()).toBe('AB-CD')
    await vi.advanceTimersByTimeAsync(2100)
    expect(f.model()).toEqual(KEY)
    await f.click('reauthorize')
    await f.click('device-start')
    await vi.advanceTimersByTimeAsync(1100)
    expect(f.get('device-error').text()).toContain('denied')
  })
})

describe('a device code', () => {
  const started = { session_id: 'd', user_code: 'AB-CD', verification_uri: 'https://x.ai/device', interval: 1, expires_in: 600 }
  const away = () => {
    throw new ApiError(502, { code: 'hub_unreachable', message: 'away / 离线' })
  }
  const openDevice = async (poll: () => unknown, start: object = started) => {
    vi.useFakeTimers()
    const f = open('grok_device', { modelValue: {} }, { '/auth/device/start': () => start, '/auth/device/poll': poll })
    await f.click('device-start')
    return { ...f, polls: () => f.post.mock.calls.filter(([path]) => path === '/auth/device/poll').length }
  }

  it('survives three outages in a row, not four', async () => {
    const answers: Array<() => unknown> = [away, away, away, () => ({ status: 'pending' }), away, away, away, away]
    const f = await openDevice(() => answers.shift()!())
    await vi.advanceTimersByTimeAsync(7100)
    expect(f.polls()).toBe(7)
    expect(f.has('device-error')).toBe(false)
    await vi.advanceTimersByTimeAsync(5000)
    expect(f.polls()).toBe(8)
    expect(f.get('device-error').text()).toContain('away')
  })

  it('gives up at once when it is refused', async () => {
    const f = await openDevice(() => {
      throw new ApiError(400, { code: 'session_expired', message: 'gone / 已失效' })
    })
    await vi.advanceTimersByTimeAsync(5000)
    expect(f.polls()).toBe(1)
    expect(f.get('device-error').text()).toContain('gone')
  })

  it('has one poll on its way at a time', async () => {
    let answer!: (v: unknown) => void
    const f = await openDevice(() => new Promise((resolve) => (answer = resolve)))
    await vi.advanceTimersByTimeAsync(1100)
    await f.click('device-poll')
    await vi.advanceTimersByTimeAsync(5000)
    expect(f.polls()).toBe(1)
    answer({ status: 'done', credentials: KEY })
    await flushPromises()
    expect(f.model()).toEqual(KEY)
  })

  it('links to HTTPS pages only', async () => {
    const f = await openDevice(() => ({}), { ...started, verification_uri_complete: 'javascript:alert(1)' })
    expect(f.has('device-url')).toBe(false)
    expect(f.get('device-error').text()).toContain('device.unsafeLink')
    await vi.advanceTimersByTimeAsync(3000)
    expect(f.polls()).toBe(0)
    const o = open('grok_oauth', { modelValue: {} }, { '/auth/oauth/start': () => ({ session_id: 's', authorize_url: 'http://auth.x.ai/a' }) })
    await o.click('oauth-start')
    expect(o.has('oauth-open')).toBe(false)
    expect(o.get('oauth-error').text()).toContain('oauth.unsafeLink')
  })
})

describe('editing an account', () => {
  it('shows what the hub has and sends only changes, an emptied one included', async () => {
    const f = open('grok_sso', edit(THIN), { '/account/remote': () => ({ migrated: true, reachable: true, account: REMOTE }) })
    expect(f.get('params').attributes('disabled')).toBeDefined()
    await flushPromises()
    expect(f.get('params').attributes('disabled')).toBeUndefined()
    expect((f.get('client-version').element as HTMLInputElement).value).toBe('1.0.45')
    expect(f.w.emitted('update:modelValue')).toBeUndefined()
    await f.get('user-agent').setValue('')
    await f.get('client-version').setValue('1.0.46')
    expect(f.model()).toEqual({ ...THIN, user_agent: '', client_version: '1.0.46' })
    await f.get('client-version').setValue('1.0.45')
    expect(f.model()).toEqual({ ...THIN, user_agent: '' })
    expect(f.has('flow')).toBe(false)
    expect(f.validate()).toBe(true)
  })

  it('locks the parameters while the hub cannot be read', async () => {
    const f = open('grok_sso', edit(THIN), { '/account/remote': () => ({ migrated: true, reachable: false, warning: 'away / 离线' }) })
    await flushPromises()
    expect(f.get('params').attributes('disabled')).toBeDefined()
    expect(f.get('remote-warning').text()).toContain('away')
    expect(f.validate()).toBe(true)
  })

  it('authorizes the saved account again and can take it back', async () => {
    const f = open('grok_sso', edit(THIN), {
      '/account/remote': () => ({ migrated: true, reachable: true, account: REMOTE }),
      '/auth/sso/convert': () => ({ credentials: KEY }),
    })
    await flushPromises()
    await f.click('reauthorize')
    await f.get('sso-input').setValue('sso=fresh')
    await f.click('sso-convert')
    expect(f.post).toHaveBeenLastCalledWith('/auth/sso/convert', { account_id: 9, sso_token: 'sso=fresh' })
    expect(f.model()).toEqual(KEY)
    await f.click('cancel-reauth')
    expect(f.model()).toEqual(THIN)
  })

  it('shows the pending issue of the account shown, with the page to act on', async () => {
    const f = open('grok_sso', edit(THIN), {
      '/account/remote': () => ({ migrated: true, reachable: false }),
      '/issue/summary': (body) => ({
        accounts: {
          '9': { code: 'account_banned', message: 'banned / 已封禁', appeal_url: 'https://appeal.example.com/a' },
          ...((body.account_ids as number[]).includes(10) ? { '10': { code: 'proxy_sync_rejected', message: 'proxy / 代理' } } : {}),
        },
      }),
    })
    await flushPromises()
    expect(f.get('issue-alert').text()).toContain('banned')
    expect(f.get('issue-alert').get('a').attributes('href')).toBe('https://appeal.example.com/a')
    await f.w.setProps({ account: { id: 10, type: 'grok_sso' } } as never)
    await flushPromises()
    expect(f.get('issue-alert').attributes('data-issue')).toBe('proxy_sync_rejected')
    expect(f.get('issue-alert').find('a').exists()).toBe(false)
  })

  it('offers to import an account from an earlier version', async () => {
    const answers: Array<() => unknown> = [
      () => {
        throw new ApiError(502, { code: 'hub_import_failed', message: 'refused / 被拒绝' })
      },
      () => KEY,
    ]
    const f = open('grok_sso', edit(LEGACY), { '/account/import-legacy': () => answers.shift()!() })
    expect(f.get('legacy').text()).toContain('auth.legacyTitle')
    expect(f.validate()).toBe(true) // saving imports it as well
    await f.click('import')
    expect(f.get('import-error').text()).toBe('refused')
    await f.click('import')
    expect(f.post).toHaveBeenLastCalledWith('/account/import-legacy', { account_id: 9 })
    expect(f.model()).toEqual(KEY)
    expect(f.has('legacy')).toBe(false)
  })

  it('shows errors of the server no field shows', () => {
    const f = open('grok_sso', { ...edit(LEGACY), errors: { account_api_key: 'rejected / 被拒绝', base_url: 'bad url' } })
    expect(f.get('server-errors').text()).toBe('auth.serverErrorsrejected')
    expect(f.get('params').text()).toContain('bad url')
  })
})
