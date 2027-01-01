import { afterEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount as vueMount, type VueWrapper } from '@vue/test-utils'
import type { PluginHost } from '@sub2api/host'
import { SSettingsPage, type PluginSettingsForm } from '@sub2api/ui'
import { cleanup, fakeCore, fakeHost } from '@sub2api/ui/testing'
import CodexSettings from './CodexSettings.vue'
import { setHost, type HubRemoteSettings } from './host'
import messages from './messages'
import { defaultPresetIdentity, formatPresetIdentity } from './presets/selector'
import { REMOTE_DEFAULTS } from './settings'
import UserAgentPresetPicker from './UserAgentPresetPicker.vue'

// Go: persona.DefaultUserAgent and persona.DefaultOriginator (default_identity_test.go holds the same strings).
const GO_DEFAULT = {
  userAgent: 'Codex Desktop/0.180.0 (Mac OS 15.7.1; arm64) unknown (Codex Desktop; 26.1215.22330)',
  originator: 'Codex Desktop'
}

let mounted: VueWrapper | undefined

/** The settings page connected to a hub that holds `remote`; `puts` are the changes sent to it. */
async function openPage(remote: Partial<HubRemoteSettings> = {}) {
  let stored = { ...REMOTE_DEFAULTS, ...remote }
  const puts: unknown[] = []
  const core = fakeCore('codex', { hub_base_url: 'http://127.0.0.1:18900', hub_api_key: 'cxh_adm_1' }, ['hub_api_key'])
  const host = fakeHost({ granted: ['plugin:manage'], plugin: 'codex', api: core.api })
  Object.assign(host, {
    pluginApi: {
      get: vi.fn(async () => ({ configured: true, reachable: true, settings: stored })),
      put: vi.fn(async (_path: string, body: object) => {
        puts.push(body)
        stored = { ...stored, ...body }
        return { configured: true, reachable: true, settings: stored }
      })
    }
  })
  setHost(host as PluginHost)
  mounted = vueMount(CodexSettings, { attachTo: document.body })
  await flushPromises()
  const settings = mounted.findComponent(SSettingsPage).props('settings') as PluginSettingsForm<Record<string, unknown>>
  return { w: mounted, settings, puts, picker: mounted.findComponent(UserAgentPresetPicker) }
}

afterEach(() => {
  mounted?.unmount()
  mounted = undefined
  setHost(null)
  cleanup()
})

describe('the global client identity', () => {
  it('is the built-in one of the Go side by default', () => {
    expect(defaultPresetIdentity()).toEqual(GO_DEFAULT)
    expect(REMOTE_DEFAULTS).toMatchObject({ user_agent: GO_DEFAULT.userAgent, originator: GO_DEFAULT.originator })
  })

  it('is always chosen with the picker, without a mode that leaves it empty', async () => {
    const { w, picker } = await openPage()
    expect(w.find('[data-testid="codex-settings-ua-mode"]').exists()).toBe(false)
    expect(picker.props()).toMatchObject(GO_DEFAULT)
  })

  it('sends the chosen preset as a pair', async () => {
    const { settings, puts, picker } = await openPage()
    const linux = formatPresetIdentity('linux-cli')
    picker.vm.$emit('change', linux)
    expect(await settings.save()).toBe(true)
    expect(puts).toMatchObject([{ user_agent: linux.userAgent, originator: linux.originator }])
  })

  it('is not saved empty', async () => {
    const { settings, puts } = await openPage()
    settings.set('user_agent', '')
    expect(await settings.save()).toBe(false)
    expect(settings.error('user_agent')).toBeTruthy()
    expect(puts).toEqual([])
  })

  it('keeps an empty originator when other settings are saved', async () => {
    const { w, settings, puts } = await openPage({ user_agent: 'codex-tui/0.180.0 (Ubuntu 24.4.0; x86_64) xterm', originator: '' })
    await w.get('[data-testid="codex-settings-session-pool-size"]').setValue('6')
    expect(await settings.save()).toBe(true)
    expect(puts).toMatchObject([{ session_pool_size: 6, originator: '' }])
    expect(settings.value().originator).toBe('')
  })
})

it('says in both languages where the time zones are set', () => {
  expect(messages.zh.settings.clientGroupHint).toContain('账号时区和全局时区在 Codex Hub 管理台设置')
  expect(messages.en.settings.clientGroupHint).toContain('time zone of each account and the global one are set in the Codex Hub console')
})
