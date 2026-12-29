import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount as vueMount, type VueWrapper } from '@vue/test-utils'
import { ref } from 'vue'
import { ApiError, type PluginHost } from '@sub2api/host'
import { SECRET_MASK, SSettingsPage, type PluginSettingsForm } from '@sub2api/ui'
import { cleanup, fakeCore, fakeHost } from '@sub2api/ui/testing'
import { readRemoteSettings } from '@subhub/plugin-ui'
// The plugin projects resolve no vue-router of their own: the console's.
import { createMemoryHistory, createRouter, RouterView } from '../../../../../web/node_modules/vue-router'
import AntigravitySettings from './AntigravitySettings.vue'
import { setHost, type HubRemoteSettings, type HubSettingsRouteResponse } from './host'
import {
  CLIENT_PERSONAS,
  isValidSessionIdleTimeoutSec,
  isValidSessionRecycleTurns,
  MAX_ACTIVE_SESSIONS_LIMIT,
  MAX_GZIP_REQUEST_MIN_BYTES,
  normalizeRemoteSettings,
  REMOTE_SETTINGS_DEFAULTS,
  UPSTREAM_ENGINES,
  UTLS_PROFILES
} from './settings'

type M = Record<string, any>

const SETTINGS_DEFAULTS = { hub_base_url: '', hub_api_key: '', ...REMOTE_SETTINGS_DEFAULTS }
const pickRemoteSettings = (values: M) =>
  normalizeRemoteSettings(readRemoteSettings(values, REMOTE_SETTINGS_DEFAULTS).settings)

const customMounted: VueWrapper[] = []
let warnSpy: ReturnType<typeof vi.spyOn> | null = null

function unmountCustom() {
  while (customMounted.length) {
    customMounted.pop()?.unmount()
  }
  setHost(null)
}

async function mountInRouter(): Promise<VueWrapper> {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [{ path: '/', component: AntigravitySettings }]
  })
  await router.push('/')
  await router.isReady()
  const w = vueMount(RouterView, { attachTo: document.body, global: { plugins: [router] } })
  customMounted.push(w)
  await flushPromises()
  return w
}

function assertBackendHubContract(s: HubRemoteSettings) {
  if (!(UPSTREAM_ENGINES as readonly string[]).includes(s.upstream_engine)) {
    throw new Error(`invalid upstream_engine: ${s.upstream_engine}`)
  }
  if (!(CLIENT_PERSONAS as readonly string[]).includes(s.client_persona)) {
    throw new Error(`invalid client_persona: ${s.client_persona}`)
  }
  if (!(UTLS_PROFILES as readonly string[]).includes(s.utls_profile)) {
    throw new Error(`invalid utls_profile: ${s.utls_profile}`)
  }
  if (!isValidSessionIdleTimeoutSec(s.session_idle_timeout_sec)) {
    throw new Error(`invalid session_idle_timeout_sec: ${s.session_idle_timeout_sec}`)
  }
  if (!Number.isInteger(s.max_active_sessions) || s.max_active_sessions < 0 || s.max_active_sessions > MAX_ACTIVE_SESSIONS_LIMIT) {
    throw new Error(`invalid max_active_sessions: ${s.max_active_sessions}`)
  }
  if (!isValidSessionRecycleTurns(s.session_recycle_turns)) {
    throw new Error(`invalid session_recycle_turns: ${s.session_recycle_turns}`)
  }
  if (!Number.isInteger(s.gzip_request_min_bytes) || s.gzip_request_min_bytes < 0 || s.gzip_request_min_bytes > MAX_GZIP_REQUEST_MIN_BYTES) {
    throw new Error(`invalid gzip_request_min_bytes: ${s.gzip_request_min_bytes}`)
  }
  if (!Number.isFinite(s.min_remaining_fraction) || s.min_remaining_fraction < 0 || s.min_remaining_fraction > 1) {
    throw new Error(`invalid min_remaining_fraction: ${s.min_remaining_fraction}`)
  }
}

async function mountSettings(values: M = {}, granted = ['plugin:manage']) {
  const core = fakeCore('antigravity', values, ['hub_api_key'])
  const host = fakeHost({ granted, plugin: 'antigravity', api: core.api })
  setHost(host as PluginHost)
  const w = await mountInRouter()
  const settings = w.findComponent(SSettingsPage).props('settings') as PluginSettingsForm<M>
  return { w, core, settings, host }
}

function mountSettingsWithHub(opts: {
  values?: M
  granted?: string[]
  remote?: Partial<HubRemoteSettings>
  onGetHub?: () => HubSettingsRouteResponse | Promise<HubSettingsRouteResponse>
  onPutHub?: () => HubSettingsRouteResponse | undefined
} = {}) {
  const locale = ref('en')
  const core = fakeCore('antigravity', opts.values ?? {}, ['hub_api_key'])
  let hubStored: HubRemoteSettings = pickRemoteSettings({ ...REMOTE_SETTINGS_DEFAULTS, ...(opts.remote ?? {}) })
  const hubGets: number[] = []
  const hubPuts: Partial<HubRemoteSettings>[] = []

  const getSpy = vi.fn(async (path: string) => {
    expect(path).toBe('/hub/settings')
    hubGets.push(hubGets.length + 1)
    if (opts.onGetHub) return await opts.onGetHub()
    return { configured: true, reachable: true, settings: { ...hubStored } } satisfies HubSettingsRouteResponse
  })

  const putSpy = vi.fn(async (path: string, body: unknown) => {
    expect(path).toBe('/hub/settings')
    const next = pickRemoteSettings({ ...hubStored, ...(body as M) })
    assertBackendHubContract(next)
    hubPuts.push(body as Partial<HubRemoteSettings>)
    const refused = opts.onPutHub?.()
    if (refused) return refused
    hubStored = { ...next }
    return { configured: true, reachable: true, settings: { ...hubStored } } satisfies HubSettingsRouteResponse
  })

  const postSpy = vi.fn()

  const host = fakeHost({ granted: opts.granted ?? ['plugin:manage'], plugin: 'antigravity', api: core.api })
  Object.assign(host.i18n, { locale })
  ;(host as unknown as { pluginApi: Record<string, unknown> }).pluginApi = {
    get: getSpy,
    put: putSpy,
    post: postSpy
  }
  setHost(host as PluginHost)

  return (async () => {
    const w = await mountInRouter()
    const settings = w.findComponent(SSettingsPage).props('settings') as PluginSettingsForm<M>
    return { w, core, settings, hubGets, hubPuts, getSpy, putSpy, postSpy, locale, hubStored: () => hubStored }
  })()
}

const remoteLocked = (w: VueWrapper) =>
  w.get('[data-testid="antigravity-settings-remote-groups"]').attributes('disabled') !== undefined
const input = (w: VueWrapper, id: string) => w.get(`[data-testid="antigravity-settings-${id}"]`)

beforeEach(() => {
  warnSpy = vi.spyOn(console, 'warn')
})

afterEach(() => {
  if (warnSpy) {
    const routerWarns = warnSpy.mock.calls.filter((args: unknown[]) =>
      String(args[0] ?? '').includes('[Vue Router warn]')
    )
    expect(routerWarns).toEqual([])
    warnSpy.mockRestore()
    warnSpy = null
  }
  unmountCustom()
  cleanup()
})

describe('AntigravitySettings', () => {
  it('saves connection-only { hub_base_url, hub_api_key } locally and pushes only the edited remote settings via PUT /hub/settings', async () => {
    const { w, core, settings, hubPuts } = await mountSettingsWithHub({ values: {} })
    expect(settings.value()).toEqual(SETTINGS_DEFAULTS)
    expect(remoteLocked(w)).toBe(true)
    expect(input(w, 'hub-base-url').attributes('placeholder')).toBe('http://127.0.0.1:18920')

    const personaValues = w
      .findAll('[data-testid="antigravity-settings-client-persona"] input')
      .map((el) => el.attributes('value'))
    expect(personaValues).toEqual(['cli', 'hub'])
    const utlsValues = w
      .findAll('[data-testid="antigravity-settings-utls-profile"] input')
      .map((el) => el.attributes('value'))
    expect(utlsValues).toEqual(['golang', 'chrome', 'randomized'])

    await input(w, 'hub-base-url').setValue('127.0.0.1:18920')
    await input(w, 'hub-api-key').setValue('agh_adm_secret_1')
    expect(await settings.save()).toBe(true)
    expect(hubPuts).toEqual([])
    expect(remoteLocked(w)).toBe(false)

    core.puts.length = 0
    await w.get('[data-testid="antigravity-settings-upstream-engine"] input[value="utls"]').setValue(true)
    await w.get('[data-testid="antigravity-settings-client-persona"] input[value="hub"]').setValue(true)
    await w.get('[data-testid="antigravity-settings-utls-profile"] input[value="randomized"]').setValue(true)
    await input(w, 'client-version').setValue('1.7.2')
    await input(w, 'utls-http2').setValue(true)
    await input(w, 'session-idle-timeout').setValue('60')
    await input(w, 'max-active-sessions').setValue('10000')
    await input(w, 'session-recycle-turns').setValue('20')
    await input(w, 'require-proxy').setValue(true)
    await input(w, 'verify-egress-on-login').setValue(true)
    await input(w, 'block-datacenter-asn').setValue(true)
    await input(w, 'block-same-subnet24').setValue(true)
    await input(w, 'block-tainted-ip').setValue(true)
    await input(w, 'block-shared-egress').setValue(true)
    await input(w, 'min-remaining-fraction').setValue('0.15')
    await input(w, 'gzip-request-min-bytes').setValue('134217728')
    settings.set('high_risk_proxy_hosts', ['isp.decodo.com'])

    expect(await settings.save()).toBe(true)
    expect(core.puts).toEqual([
      {
        hub_base_url: '127.0.0.1:18920',
        hub_api_key: SECRET_MASK
      }
    ])
    expect(hubPuts).toHaveLength(1)
    expect(hubPuts[0]).toEqual({
      upstream_engine: 'utls',
      client_persona: 'hub',
      utls_profile: 'randomized',
      client_version: '1.7.2',
      utls_http2: true,
      session_idle_timeout_sec: 60,
      max_active_sessions: 10000,
      session_recycle_turns: 20,
      require_proxy: true,
      verify_egress_on_login: true,
      block_datacenter_asn: true,
      block_same_subnet24: true,
      block_tainted_ip: true,
      block_shared_egress: true,
      min_remaining_fraction: 0.15,
      gzip_request_min_bytes: 134217728,
      high_risk_proxy_hosts: ['isp.decodo.com']
    })
  })

  it('locks remote settings when Hub is unreachable or hub_base_url is edited unsaved', async () => {
    let up = false
    const { w, settings, hubPuts } = await mountSettingsWithHub({
      values: { hub_base_url: 'http://10.0.0.9:18920', hub_api_key: 'agh_adm_1' },
      onGetHub: () =>
        up
          ? { configured: true, reachable: true, settings: pickRemoteSettings({ max_active_sessions: 32 }) }
          : { configured: true, reachable: false, warning: 'cannot reach Antigravity Hub / 无法连接 Antigravity Hub' }
    })

    expect(remoteLocked(w)).toBe(true)
    expect(w.get('[data-testid="antigravity-settings-remote-warning"]').text()).toContain('cannot reach Antigravity Hub')

    up = true
    await w.get('[data-testid="antigravity-settings-remote-retry"]').trigger('click')
    await flushPromises()
    expect(remoteLocked(w)).toBe(false)
    expect(settings.value().max_active_sessions).toBe(32)

    await input(w, 'hub-base-url').setValue('http://10.0.0.10:18920')
    expect(remoteLocked(w)).toBe(true)
    expect(w.get('[data-testid="antigravity-settings-remote-locked"]').text()).toBe('settings.lockedUrlChanged')
    expect(await settings.save()).toBe(true)
    expect(hubPuts).toEqual([])
  })

  it('never sends what the hub did not report, nor agy_bin, which is read-only', async () => {
    const { w, settings, hubPuts } = await mountSettingsWithHub({
      values: { hub_base_url: 'http://127.0.0.1:18920', hub_api_key: 'agh_adm_1' },
      // An older hub, or a newer one: neither block_shared_egress nor require_proxy is in the answer.
      onGetHub: () => ({
        configured: true,
        reachable: true,
        settings: { upstream_engine: 'auto', agy_bin: '/opt/agy' } as HubRemoteSettings
      })
    })
    const agyBin = input(w, 'agy-bin')
    expect((agyBin.element as HTMLInputElement).value).toBe('/opt/agy')
    expect(agyBin.attributes('disabled')).toBeDefined()

    settings.set('agy_bin', '/tmp/evil')
    await input(w, 'max-active-sessions').setValue('16')
    expect(await settings.save()).toBe(true)
    expect(hubPuts).toEqual([{ max_active_sessions: 16 }])
  })

  it('keeps edits and shows localized error when PUT /hub/settings fails', async () => {
    let refuse = true
    const { w, settings, locale } = await mountSettingsWithHub({
      values: { hub_base_url: 'http://127.0.0.1:18920', hub_api_key: 'agh_adm_1' },
      onPutHub: () =>
        refuse
          ? { configured: true, reachable: false, warning: 'hub busy / Hub 繁忙' }
          : undefined
    })

    await input(w, 'max-active-sessions').setValue('16')
    expect(await settings.save()).toBe(false)
    await flushPromises()
    expect(settings.dirty.value).toBe(true)
    expect(w.get('[data-testid="antigravity-settings-remote-save-error"]').text()).toContain('hub busy')

    locale.value = 'zh'
    await flushPromises()
    expect(w.get('[data-testid="antigravity-settings-remote-save-error"]').text()).toContain('Hub 繁忙')

    refuse = false
    expect(await settings.save()).toBe(true)
    expect(w.find('[data-testid="antigravity-settings-remote-save-error"]').exists()).toBe(false)
  })

  it('saves dirty connection fields before calling POST /hub/test and renders test result or error', async () => {
    const { w, core, host } = await mountSettings({})
    const postSpy = vi.fn(async () => ({
      normalized_url: 'http://127.0.0.1:18920',
      health_ok: true,
      auth_checked: true,
      auth_ok: true,
      total_accounts: 8,
      active_accounts: 7,
      message: 'Antigravity Hub healthy and management key verified'
    }))
    ;(host as any).pluginApi = { post: postSpy }

    await input(w, 'hub-base-url').setValue('127.0.0.1:18920')
    await input(w, 'hub-api-key').setValue('agh_adm_live')
    await w.get('[data-testid="antigravity-settings-test-btn"]').trigger('click')
    await flushPromises()

    expect(core.puts).toHaveLength(1)
    expect(postSpy).toHaveBeenCalledWith('/hub/test', {
      hub_base_url: '127.0.0.1:18920',
      hub_api_key: SECRET_MASK
    })
    expect(w.get('[data-testid="antigravity-settings-test-ok"]').text()).toContain('http://127.0.0.1:18920')

    postSpy.mockRejectedValueOnce(new ApiError(502, { code: 'hub_unreachable', message: 'connection refused' }))
    await w.get('[data-testid="antigravity-settings-test-btn"]').trigger('click')
    await flushPromises()
    expect(w.get('[data-testid="antigravity-settings-test-error"]').text()).toContain('connection refused')
  })

  it('validates connection, session, and protection fields aligned with engine/settings.go', async () => {
    const cases: Array<{ name: string; set: M; ok: boolean; errorField?: string; errorKey?: string }> = [
      { name: 'defaults', set: {}, ok: true },
      { name: 'bare host:port hub_base_url', set: { hub_base_url: '127.0.0.1:18920' }, ok: true },
      { name: 'http default hub_base_url', set: { hub_base_url: 'http://127.0.0.1:18920' }, ok: true },
      { name: 'https hub_base_url', set: { hub_base_url: 'https://agh.example.com' }, ok: true },
      { name: 'hub_base_url with query rejected', set: { hub_base_url: 'http://127.0.0.1:18920?x=1' }, ok: false },
      { name: 'hub_api_key with space rejected', set: { hub_api_key: 'agh_adm_bad key' }, ok: false },
      { name: 'upstream_engine invalid enum rejected', set: { upstream_engine: 'bad' }, ok: false },
      { name: 'client_persona cli ok', set: { client_persona: 'cli' }, ok: true },
      { name: 'client_persona hub ok', set: { client_persona: 'hub' }, ok: true },
      { name: 'client_persona ide rejected', set: { client_persona: 'ide' }, ok: false },
      { name: 'client_persona browser rejected', set: { client_persona: 'browser' }, ok: false },
      { name: 'utls_profile golang ok', set: { utls_profile: 'golang' }, ok: true },
      { name: 'utls_profile chrome ok', set: { utls_profile: 'chrome' }, ok: true },
      { name: 'utls_profile randomized ok', set: { utls_profile: 'randomized' }, ok: true },
      { name: 'utls_profile firefox rejected', set: { utls_profile: 'firefox' }, ok: false },
      { name: 'utls_profile safari rejected', set: { utls_profile: 'safari' }, ok: false },
      { name: 'utls_profile edge rejected', set: { utls_profile: 'edge' }, ok: false },
      { name: 'session_idle_timeout_sec 0 ok', set: { session_idle_timeout_sec: 0 }, ok: true },
      { name: 'session_idle_timeout_sec 60 ok', set: { session_idle_timeout_sec: 60 }, ok: true },
      { name: 'session_idle_timeout_sec 86400 ok', set: { session_idle_timeout_sec: 86400 }, ok: true },
      { name: 'session_idle_timeout_sec negative rejected', set: { session_idle_timeout_sec: -1 }, ok: false },
      {
        name: 'session_idle_timeout_sec 1 rejected',
        set: { session_idle_timeout_sec: 1 },
        ok: false,
        errorField: 'session_idle_timeout_sec',
        errorKey: 'settings.sessionIdleTimeoutInvalid'
      },
      {
        name: 'session_idle_timeout_sec 59 rejected',
        set: { session_idle_timeout_sec: 59 },
        ok: false,
        errorField: 'session_idle_timeout_sec',
        errorKey: 'settings.sessionIdleTimeoutInvalid'
      },
      { name: 'session_idle_timeout_sec > 86400 rejected', set: { session_idle_timeout_sec: 86401 }, ok: false },
      { name: 'session_recycle_turns 0 ok', set: { session_recycle_turns: 0 }, ok: true },
      { name: 'session_recycle_turns 20 ok', set: { session_recycle_turns: 20 }, ok: true },
      { name: 'session_recycle_turns 100000 ok', set: { session_recycle_turns: 100000 }, ok: true },
      { name: 'session_recycle_turns negative rejected', set: { session_recycle_turns: -1 }, ok: false },
      {
        name: 'session_recycle_turns 1 rejected',
        set: { session_recycle_turns: 1 },
        ok: false,
        errorField: 'session_recycle_turns',
        errorKey: 'settings.sessionRecycleTurnsInvalid'
      },
      {
        name: 'session_recycle_turns 19 rejected',
        set: { session_recycle_turns: 19 },
        ok: false,
        errorField: 'session_recycle_turns',
        errorKey: 'settings.sessionRecycleTurnsInvalid'
      },
      { name: 'session_recycle_turns > 100000 rejected', set: { session_recycle_turns: 100001 }, ok: false },
      { name: 'max_active_sessions 0 ok', set: { max_active_sessions: 0 }, ok: true },
      { name: 'max_active_sessions 10000 ok', set: { max_active_sessions: 10000 }, ok: true },
      { name: 'max_active_sessions > 10000 rejected', set: { max_active_sessions: 10001 }, ok: false },
      { name: 'gzip_request_min_bytes 0 ok', set: { gzip_request_min_bytes: 0 }, ok: true },
      { name: 'gzip_request_min_bytes 134217728 ok', set: { gzip_request_min_bytes: 134217728 }, ok: true },
      { name: 'gzip_request_min_bytes > 134217728 rejected', set: { gzip_request_min_bytes: 134217729 }, ok: false },
      { name: 'min_remaining_fraction 0.25 ok', set: { min_remaining_fraction: 0.25 }, ok: true },
      { name: 'min_remaining_fraction > 1 rejected', set: { min_remaining_fraction: 1.2 }, ok: false },
      { name: 'min_remaining_fraction NaN rejected', set: { min_remaining_fraction: Number.NaN }, ok: false },
      { name: 'min_remaining_fraction Infinity rejected', set: { min_remaining_fraction: Number.POSITIVE_INFINITY }, ok: false },
      { name: 'high_risk_proxy_hosts with space rejected', set: { high_risk_proxy_hosts: ['bad host.com'] }, ok: false }
    ]

    const { settings } = await mountSettings({})
    for (const c of cases) {
      for (const [k, v] of Object.entries(SETTINGS_DEFAULTS)) {
        settings.set(k, Array.isArray(v) ? [...v] : v)
      }
      for (const [k, v] of Object.entries(c.set)) settings.set(k, v)
      expect(await settings.validate(), c.name).toBe(c.ok)
      if (c.errorField && c.errorKey) {
        expect(settings.error(c.errorField), c.name).toBe(c.errorKey)
      }
    }
  })
})
