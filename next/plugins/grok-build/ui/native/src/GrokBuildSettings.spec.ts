import { afterEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { ref } from 'vue'
import { ApiError, type PluginHost } from '@sub2api/host'
import { SECRET_MASK, SSettingsPage, type PluginSettingsForm } from '@sub2api/ui'
import { cleanup, fakeCore, fakeHost } from '@sub2api/ui/testing'
import GrokBuildSettings from './GrokBuildSettings.vue'
import { setHost, type HubSettingsResponse } from './host'
import { REMOTE_DEFAULTS } from './settings'

type M = Record<string, any>
const CONNECTED = { hub_base_url: 'http://10.0.0.1:18910', hub_api_key: 'gkh_adm_x' }
const HUB = { ...REMOTE_DEFAULTS, client_version: '1.0.45', session_pool_size: 6 }
const mounted: VueWrapper[] = []

async function open(values: M, opts: { hub?: () => HubSettingsResponse; accounts?: M[]; post?: (path: string, body: M) => unknown; put?: () => unknown } = {}) {
  const core = fakeCore('grok_build', values, ['hub_api_key'])
  const accounts = opts.accounts ?? []
  const patch = vi.fn(async (_path: string, _body: unknown) => null)
  const api = {
    ...core.api,
    get: async (path: string) => {
      const id = /^\/accounts\/(\d+)$/.exec(path)?.[1]
      return id ? accounts.find((a) => a.id === Number(id)) : core.api.get(path)
    },
    list: vi.fn(async (_path: string, query: M) => {
      const items = accounts.slice((query.page - 1) * query.page_size, query.page * query.page_size)
      // As the core: the list carries no credentials.
      return { items: items.map(({ id, name }) => ({ id, name })), paged: true, page: { page: query.page, page_size: query.page_size, total: accounts.length } }
    }),
    patch,
  }
  const hub = vi.fn(opts.hub ?? (() => ({ configured: true, reachable: true, settings: HUB })))
  const put = vi.fn(async (_path: string, body: unknown) => opts.put?.() ?? { configured: true, reachable: true, settings: body })
  const post = vi.fn(async (path: string, body: M) => opts.post?.(path, body))
  const host = fakeHost({ granted: ['plugin:manage'], plugin: 'grok_build', api: api as never })
  Object.assign(host.i18n, { locale: ref('en') })
  Object.assign(host, {
    pluginApi: { get: async () => hub(), put, post },
    t: (k: string, p?: M) => (p ? `${k}:${JSON.stringify(p)}` : k),
  })
  setHost(host as PluginHost)
  const w = mount(GrokBuildSettings, { attachTo: document.body })
  mounted.push(w)
  await flushPromises()
  const settings = w.findComponent(SSettingsPage).props('settings') as PluginSettingsForm<M>
  const get = (id: string) => w.get(`[data-testid="grok-build-${id}"]`)
  return { w, core, api, hub, put, post, patch, settings, get, locked: () => get('settings-remote-groups').attributes('disabled') !== undefined }
}

afterEach(() => {
  mounted.splice(0).forEach((w) => w.unmount())
  setHost(null)
  cleanup()
})

describe('GrokBuildSettings', () => {
  it('stores the connection alone and opens the hub settings once they are loaded', async () => {
    // Values stored before 0.4.0 are neither shown nor sent on.
    const f = await open({ client_version: '0.9', session_pool_size: 64 })
    expect(f.locked()).toBe(true)
    expect(f.settings.get('session_pool_size')).toBe(REMOTE_DEFAULTS.session_pool_size)
    await f.get('settings-hub-base-url').setValue('10.0.0.1:18910')
    await f.get('settings-hub-api-key').setValue('gkh_adm_x')
    expect(await f.settings.save()).toBe(true)
    expect(f.core.puts).toEqual([{ hub_base_url: '10.0.0.1:18910', hub_api_key: 'gkh_adm_x' }])
    expect(f.put).not.toHaveBeenCalled()
    expect(f.locked()).toBe(false)
    expect(f.settings.get('client_version')).toBe('1.0.45')
  })

  it('writes only the settings that were edited to the hub', async () => {
    const f = await open(CONNECTED)
    await f.get('settings-default-base-url').setValue('https://api.x.ai/v1')
    await f.get('settings-session-ttl-minutes').setValue('60')
    await f.get('settings-proactive-refresh').setValue(false)
    expect(await f.settings.save()).toBe(true)
    expect(f.put).toHaveBeenCalledWith('/hub/settings', {
      default_base_url: 'https://api.x.ai/v1',
      session_ttl_minutes: 60,
      proactive_refresh_enabled: false,
    })
    expect(f.core.puts.at(-1)).toEqual({ ...CONNECTED, hub_api_key: SECRET_MASK })
  })

  it('shows the proxy requirement and web SSO off unless the hub says otherwise', async () => {
    const f = await open(CONNECTED, { hub: () => ({ configured: true, reachable: true, settings: { ...HUB, require_proxy: true } }) })
    expect(REMOTE_DEFAULTS).toMatchObject({ require_proxy: false, web_sso_enabled: false })
    expect(f.settings.get('require_proxy')).toBe(true)
    expect(f.settings.get('web_sso_enabled')).toBe(false)
    await f.get('settings-web-sso').setValue(true)
    expect(await f.settings.save()).toBe(true)
    expect(f.put).toHaveBeenCalledWith('/hub/settings', { web_sso_enabled: true })
  })

  it('never sends the settings of one hub to another', async () => {
    const f = await open(CONNECTED)
    await f.get('settings-client-version').setValue('9')
    await f.get('settings-hub-base-url').setValue('http://10.0.0.2:18910')
    expect(f.locked()).toBe(true)
    expect(f.get('settings-remote-locked').text()).toBe('settings.lockedUrlChanged')
    await f.settings.save()
    expect(f.put).not.toHaveBeenCalled()
  })

  it('stays locked and says why when the hub cannot be read', async () => {
    const f = await open(CONNECTED, { hub: () => ({ configured: true, reachable: false, warning: 'away / 离线' }) })
    expect(f.locked()).toBe(true)
    expect(f.get('settings-remote-warning').text()).toContain('away')
    expect(f.get('sync-start').attributes('disabled')).toBeDefined()
  })

  it('says that the connection is saved when the hub refuses its settings', async () => {
    const f = await open(CONNECTED, {
      put: () => {
        throw new ApiError(502, { code: 'x', message: 'refused / 被拒绝' })
      },
    })
    await f.get('settings-client-version').setValue('9')
    expect(await f.settings.save()).toBe(false)
    expect(f.get('settings-remote-save-error').text()).toContain('refused')
  })

  it('refuses an account key as the management key', async () => {
    const f = await open({})
    await f.get('settings-hub-api-key').setValue('gkh_ak_x')
    expect(await f.settings.validate()).toBe(false)
  })

  it('tests the connection after saving it', async () => {
    const f = await open({}, {
      post: () => ({ normalized_url: 'http://h:18910', message: 'fine / 正常', total_accounts: 3, active_accounts: 2 }),
    })
    await f.get('settings-hub-base-url').setValue('h:18910')
    await f.get('settings-test-btn').trigger('click')
    await flushPromises()
    expect(f.core.puts).toHaveLength(1)
    expect(f.post).toHaveBeenCalledWith('/hub/test', { hub_base_url: 'h:18910', hub_api_key: '' })
    expect(f.get('settings-test-ok').text()).toContain('finesettings.testAccountsSummary:{"total":3,"active":2}')
    expect(f.get('settings-private-ip-hint').text()).toBe('settings.hubPrivateIpHint')
  })

  it('moves accounts of earlier versions to the hub, across pages', async () => {
    const thin = Array.from({ length: 200 }, (_, i) => ({ id: i + 10, name: 'n', credentials: { account_api_key: SECRET_MASK } }))
    const accounts = [
      { id: 1, name: 'a', credentials: { access_token: SECRET_MASK } },
      ...thin,
      { id: 2, name: 'b', credentials: { access_token: SECRET_MASK } },
      { id: 3, name: 'c', credentials: {} },
    ]
    const f = await open(CONNECTED, {
      accounts,
      post: (_path, body) => {
        if (body.account_id === 2) throw new ApiError(502, { code: 'hub_import_failed', message: 'refused / 被拒绝' })
        return { account_api_key: 'gkh_ak_1', remote_account_id: 21 }
      },
    })
    await f.get('sync-start').trigger('click')
    await vi.waitFor(() => f.get('sync-result'))
    expect(f.api.list).toHaveBeenCalledWith('/accounts', { plugin_key: 'grok_build', page: 2, page_size: 200 })
    expect(f.post.mock.calls).toEqual([
      ['/account/import-legacy', { account_id: 1 }],
      ['/account/import-legacy', { account_id: 2 }],
    ])
    expect(f.patch.mock.calls).toEqual([['/accounts/1', { credentials: { account_api_key: 'gkh_ak_1', remote_account_id: 21 } }]])
    const text = f.get('sync-result').text()
    expect(text).toContain('sync.result:{"imported":1,"skipped":201,"failed":1}')
    expect(text).toContain('#2 b: refused')
  })
})
