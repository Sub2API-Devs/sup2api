import { afterEach, expect, it, vi } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import type { PluginHost } from '@sub2api/host'
import { SSettingsPage, type PluginSettingsForm } from '@sub2api/ui'
import { cleanup, fakeCore, fakeHost } from '@sub2api/ui/testing'
import CodexSettings from './CodexSettings.vue'
import { setHost } from './host'
import { REMOTE_DEFAULTS } from './settings'

let mounted: VueWrapper | undefined

/** The settings page over a Hub holding `stored`; `puts` are the bodies sent to it. */
async function openPage(stored: Record<string, unknown>) {
  const puts: Record<string, unknown>[] = []
  const answer = () => ({ configured: true, reachable: true, settings: stored, server_timezone: 'Europe/Berlin' })
  const core = fakeCore('codex', { hub_base_url: 'http://127.0.0.1:18900', hub_api_key: 'cxh_adm_1' }, ['hub_api_key'])
  const host = fakeHost({ granted: ['plugin:manage'], plugin: 'codex', api: core.api })
  Object.assign(host, {
    t: (key: string, params?: object) => (params ? `${key}:${JSON.stringify(params)}` : key),
    pluginApi: {
      get: vi.fn(async () => answer()),
      put: vi.fn(async (_path: string, body: Record<string, unknown>) => {
        puts.push(body)
        stored = { ...stored, ...body }
        return answer()
      })
    }
  })
  setHost(host as PluginHost)
  const w = (mounted = mount(CodexSettings, { attachTo: document.body }))
  await flushPromises()
  const settings = w.findComponent(SSettingsPage).props('settings') as PluginSettingsForm<Record<string, unknown>>
  return { w, puts, settings, field: () => w.find('[data-testid="codex-settings-timezone"] input') }
}

afterEach(() => {
  mounted?.unmount()
  setHost(null)
  cleanup()
})

it('names the time zone of the server and saves another one without resetting the other settings', async () => {
  const stored = { ...REMOTE_DEFAULTS, session_pool_size: 9, telemetry_enabled: true }
  const { puts, settings, field } = await openPage(stored)
  expect((field().element as HTMLInputElement).value).toBe('settings.timezoneServer:{"zone":"Europe/Berlin"}')

  await field().trigger('focus')
  await field().setValue('Asia/Shanghai')
  await field().trigger('keydown', { key: 'Enter' })
  expect(await settings.save()).toBe(true)
  expect(puts).toEqual([{ ...stored, timezone: 'Asia/Shanghai' }])
})

it('refuses an invalid time zone at its field', async () => {
  const { puts, settings, w } = await openPage({ ...REMOTE_DEFAULTS })
  settings.set('timezone', 'Mars/Base')
  expect(await settings.save()).toBe(false)
  await flushPromises()
  expect(w.text()).toContain('timezone.invalid')
  expect(puts).toEqual([])
})

it('neither shows, lists nor sends the time zone of an older Hub', async () => {
  const old: Record<string, unknown> = { ...REMOTE_DEFAULTS }
  delete old.timezone
  const { puts, settings, w, field } = await openPage(old)
  expect(field().exists()).toBe(false)
  expect(w.find('[data-testid="codex-settings-remote-incomplete"]').exists()).toBe(false)
  settings.set('session_pool_size', 6)
  expect(await settings.save()).toBe(true)
  expect(puts).toEqual([{ ...old, session_pool_size: 6 }])
})
