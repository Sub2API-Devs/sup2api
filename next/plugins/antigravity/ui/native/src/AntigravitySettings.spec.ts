import { afterEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount as vueMount, type VueWrapper } from '@vue/test-utils'
import { ref } from 'vue'
import { ApiError, type PluginHost } from '@sub2api/host'
import { SECRET_MASK, SSettingsPage, type PluginSettingsForm } from '@sub2api/ui'
import { cleanup, fakeCore, fakeHost, mountSettings as mount } from '@sub2api/ui/testing'
import AntigravitySettings from './AntigravitySettings.vue'
import { setHost, useAntigravityHost, type HubRemoteSettings, type HubSettingsRouteResponse } from './host'
import { pickRemoteSettings, REMOTE_SETTINGS_DEFAULTS, SETTINGS_DEFAULTS } from './settings'

type M = Record<string, any>

const mountSettings = (values: M = {}, granted = ['plugin:manage']) =>
  mount(AntigravitySettings, { plugin: 'antigravity', setHost, values, granted, secrets: ['hub_api_key'] })

const customMounted: VueWrapper[] = []

function unmountCustom() {
  while (customMounted.length) {
    customMounted.pop()?.unmount()
  }
  setHost(null)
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
  const hubPuts: HubRemoteSettings[] = []

  const getSpy = vi.fn(async (path: string) => {
    expect(path).toBe('/hub/settings')
    hubGets.push(hubGets.length + 1)
    if (opts.onGetHub) return await opts.onGetHub()
    return { configured: true, reachable: true, settings: { ...hubStored } } satisfies HubSettingsRouteResponse
  })

  const putSpy = vi.fn(async (path: string, body: unknown) => {
    expect(path).toBe('/hub/settings')
    const next = pickRemoteSettings(body as M)
    hubPuts.push(next)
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
    const w = vueMount(AntigravitySettings, { attachTo: document.body })
    customMounted.push(w)
    await flushPromises()
    const settings = w.findComponent(SSettingsPage).props('settings') as PluginSettingsForm<M>
    return { w, core, settings, hubGets, hubPuts, getSpy, putSpy, postSpy, locale, hubStored: () => hubStored }
  })()
}

const remoteLocked = (w: VueWrapper) =>
  w.get('[data-testid="antigravity-settings-remote-groups"]').attributes('disabled') !== undefined
const input = (w: VueWrapper, id: string) => w.get(`[data-testid="antigravity-settings-${id}"]`)

afterEach(() => {
  unmountCustom()
  cleanup()
})

describe('AntigravitySettings', () => {
  it('saves connection-only { hub_base_url, hub_api_key } locally and pushes edited 24 remote settings via PUT /hub/settings', async () => {
    const { w, core, settings, hubPuts } = await mountSettingsWithHub({ values: {} })
    expect(settings.value()).toEqual(SETTINGS_DEFAULTS)
    expect(remoteLocked(w)).toBe(true)

    await input(w, 'hub-base-url').setValue('127.0.0.1:18910')
    await input(w, 'hub-api-key').setValue('agh_adm_secret_1')
    expect(await settings.save()).toBe(true)
    expect(hubPuts).toEqual([])
    expect(remoteLocked(w)).toBe(false)

    core.puts.length = 0
    await w.get('[data-testid="antigravity-settings-upstream-engine"] input[value="utls"]').setValue(true)
    await w.get('[data-testid="antigravity-settings-client-persona"] input[value="ide"]').setValue(true)
    await w.get('[data-testid="antigravity-settings-utls-profile"] input[value="chrome"]').setValue(true)
    await input(w, 'client-version').setValue('1.7.2')
    await input(w, 'utls-http2').setValue(true)
    await input(w, 'session-idle-timeout').setValue('1200')
    await input(w, 'max-active-sessions').setValue('64')
    await input(w, 'session-recycle-turns').setValue('500')
    await input(w, 'require-proxy').setValue(true)
    await input(w, 'verify-egress-on-login').setValue(true)
    await input(w, 'block-datacenter-asn').setValue(true)
    await input(w, 'block-same-subnet24').setValue(true)
    await input(w, 'block-tainted-ip').setValue(true)
    await input(w, 'min-remaining-fraction').setValue('0.15')
    await input(w, 'gzip-request-min-bytes').setValue('4096')
    settings.set('high_risk_proxy_hosts', ['isp.decodo.com'])

    expect(await settings.save()).toBe(true)
    expect(core.puts).toEqual([
      {
        hub_base_url: '127.0.0.1:18910',
        hub_api_key: SECRET_MASK
      }
    ])
    expect(hubPuts).toHaveLength(1)
    expect(hubPuts[0]).toEqual({
      ...REMOTE_SETTINGS_DEFAULTS,
      upstream_engine: 'utls',
      client_persona: 'ide',
      utls_profile: 'chrome',
      client_version: '1.7.2',
      utls_http2: true,
      session_idle_timeout_sec: 1200,
      max_active_sessions: 64,
      session_recycle_turns: 500,
      require_proxy: true,
      verify_egress_on_login: true,
      block_datacenter_asn: true,
      block_same_subnet24: true,
      block_tainted_ip: true,
      min_remaining_fraction: 0.15,
      gzip_request_min_bytes: 4096,
      high_risk_proxy_hosts: ['isp.decodo.com']
    })
  })

  it('locks remote settings when Hub is unreachable or hub_base_url is edited unsaved', async () => {
    let up = false
    const { w, settings, hubPuts } = await mountSettingsWithHub({
      values: { hub_base_url: 'http://10.0.0.9:18910', hub_api_key: 'agh_adm_1' },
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

    await input(w, 'hub-base-url').setValue('http://10.0.0.10:18910')
    expect(remoteLocked(w)).toBe(true)
    expect(w.get('[data-testid="antigravity-settings-remote-locked"]').text()).toBe('settings.lockedUrlChanged')
    expect(await settings.save()).toBe(true)
    expect(hubPuts).toEqual([])
  })

  it('keeps edits and shows localized error when PUT /hub/settings fails', async () => {
    let refuse = true
    const { w, settings, locale } = await mountSettingsWithHub({
      values: { hub_base_url: 'http://127.0.0.1:18910', hub_api_key: 'agh_adm_1' },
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
    const { w, core } = await mountSettings({})
    const host = useAntigravityHost()
    const postSpy = vi.fn(async () => ({
      normalized_url: 'http://127.0.0.1:18910',
      health_ok: true,
      auth_checked: true,
      auth_ok: true,
      total_accounts: 8,
      active_accounts: 7,
      message: 'Antigravity Hub healthy and management key verified'
    }))
    ;(host as any).pluginApi = { post: postSpy }

    await input(w, 'hub-base-url').setValue('127.0.0.1:18910')
    await input(w, 'hub-api-key').setValue('agh_adm_live')
    await w.get('[data-testid="antigravity-settings-test-btn"]').trigger('click')
    await flushPromises()

    expect(core.puts).toHaveLength(1)
    expect(postSpy).toHaveBeenCalledWith('/hub/test', {
      hub_base_url: '127.0.0.1:18910',
      hub_api_key: SECRET_MASK
    })
    expect(w.get('[data-testid="antigravity-settings-test-ok"]').text()).toContain('http://127.0.0.1:18910')

    postSpy.mockRejectedValueOnce(new ApiError(502, { code: 'hub_unreachable', message: 'connection refused' }))
    await w.get('[data-testid="antigravity-settings-test-btn"]').trigger('click')
    await flushPromises()
    expect(w.get('[data-testid="antigravity-settings-test-error"]').text()).toContain('connection refused')
  })

  it('validates connection, session, and protection fields', async () => {
    const cases: Array<{ name: string; set: M; ok: boolean }> = [
      { name: 'defaults', set: {}, ok: true },
      { name: 'bare host:port hub_base_url', set: { hub_base_url: '127.0.0.1:18910' }, ok: true },
      { name: 'https hub_base_url', set: { hub_base_url: 'https://agh.example.com' }, ok: true },
      { name: 'hub_base_url with query rejected', set: { hub_base_url: 'http://127.0.0.1:18910?x=1' }, ok: false },
      { name: 'hub_api_key with space rejected', set: { hub_api_key: 'agh_adm_bad key' }, ok: false },
      { name: 'upstream_engine invalid enum rejected', set: { upstream_engine: 'bad' }, ok: false },
      { name: 'client_persona invalid enum rejected', set: { client_persona: 'browser' }, ok: false },
      { name: 'utls_profile invalid enum rejected', set: { utls_profile: 'edge' }, ok: false },
      { name: 'min_remaining_fraction 0.25 ok', set: { min_remaining_fraction: 0.25 }, ok: true },
      { name: 'min_remaining_fraction > 1 rejected', set: { min_remaining_fraction: 1.2 }, ok: false },
      { name: 'session_idle_timeout_sec negative rejected', set: { session_idle_timeout_sec: -1 }, ok: false },
      { name: 'high_risk_proxy_hosts with space rejected', set: { high_risk_proxy_hosts: ['bad host.com'] }, ok: false }
    ]

    for (const c of cases) {
      const { settings } = await mountSettings({})
      for (const [k, v] of Object.entries(c.set)) settings.set(k, v)
      expect(await settings.validate(), c.name).toBe(c.ok)
      cleanup()
    }
  })
})
