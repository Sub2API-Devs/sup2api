import { afterEach, describe, expect, it } from 'vitest'
import type { VueWrapper } from '@vue/test-utils'
import { cleanup, mountSettings as mount } from '@sub2api/ui/testing'
import CodexSettings from './CodexSettings.vue'
import { setHost } from './host'

type M = Record<string, any>

/** CodexSettings over a fake core holding `values` (no secrets: ui.settings.secrets is empty). */
const mountSettings = (values: M = {}, granted = ['plugin:manage']) => mount(CodexSettings, { plugin: 'codex', setHost, values, granted })
const input = (w: VueWrapper, id: string) => w.get(`[data-testid="codex-settings-${id}"]`)

afterEach(cleanup)

describe('CodexSettings', () => {
  it('fills defaults and saves the whole value', async () => {
    const { w, core, settings } = await mountSettings({})
    expect(settings.value()).toEqual({
      user_agent: '',
      originator: '',
      session_pool_size: 4,
      session_ttl_minutes: 240,
      turn_pool_size: 5,
      turn_ttl_minutes: 10,
      native_websocket: true,
      ws_max_connections: 8
    })
    expect(settings.dirty.value).toBe(false)
    await input(w, 'user-agent').setValue('my-agent/1.0 (Linux 6.12.0; x86_64)')
    await input(w, 'session-pool-size').setValue('6')
    await input(w, 'session-ttl-minutes').setValue('180')
    await input(w, 'turn-pool-size').setValue('7')
    await input(w, 'turn-ttl-minutes').setValue('15')
    await input(w, 'native-websocket').setValue(false)
    await input(w, 'ws-max-connections').setValue('4')
    expect(await settings.save()).toBe(true)
    expect(core.puts).toEqual([
      {
        user_agent: 'my-agent/1.0 (Linux 6.12.0; x86_64)',
        originator: '',
        session_pool_size: 6,
        session_ttl_minutes: 180,
        turn_pool_size: 7,
        turn_ttl_minutes: 15,
        native_websocket: false,
        ws_max_connections: 4
      }
    ])
  })

  it('labels, help and placeholders', async () => {
    const { w } = await mountSettings({ originator: 'ops' })
    for (const key of [
      'settings.userAgent',
      'settings.userAgentHint',
      'settings.originator',
      'settings.originatorHint',
      'settings.sessionPoolSize',
      'settings.sessionPoolSizeHint',
      'settings.sessionTtlMinutes',
      'settings.sessionTtlMinutesHint',
      'settings.turnPoolSize',
      'settings.turnPoolSizeHint',
      'settings.turnTtlMinutes',
      'settings.turnTtlMinutesHint',
      'settings.nativeWebSocket',
      'settings.nativeWebSocketHint',
      'settings.wsMaxConnections',
      'settings.wsMaxConnectionsHint'
    ]) {
      expect(w.text()).toContain(key)
    }
    expect(input(w, 'user-agent').attributes('placeholder')).toBe('codex-tui/0.178.0')
    expect(input(w, 'originator').attributes('placeholder')).toBe('codex-tui')
    expect(input(w, 'session-pool-size').attributes('placeholder')).toBe('4')
    expect(input(w, 'session-ttl-minutes').attributes('placeholder')).toBe('240')
    expect(input(w, 'turn-pool-size').attributes('placeholder')).toBe('5')
    expect(input(w, 'turn-ttl-minutes').attributes('placeholder')).toBe('10')
    expect(input(w, 'ws-max-connections').attributes('placeholder')).toBe('8')
    expect((input(w, 'native-websocket').element as HTMLInputElement).checked).toBe(true)
    expect((input(w, 'originator').element as HTMLInputElement).value).toBe('ops')
  })

  it('without edit rights every control is disabled and there is no save bar', async () => {
    const { w } = await mountSettings({}, [])
    expect(w.find('fieldset').attributes('disabled')).toBeDefined()
    expect(w.find('[data-testid="settings-save-bar"]').exists()).toBe(false)
  })

  it('populates default User-Agent from built-in Linux, shell presets and custom shell input', async () => {
    const { w, core, settings } = await mountSettings({})
    const osSelect = w.get('[data-testid="codex-settings-ua-os"]')
    expect(osSelect.findAll('option').map((o) => o.text())).toEqual(['agent.uaModeDefault', 'Ubuntu', 'Debian', 'Arch Linux', 'Fedora', 'agent.uaModeCustom'])
    await osSelect.setValue('2') // debian
    expect(settings.value().user_agent).toBe('codex-tui/0.178.0 (Debian 12.0.0; x86_64) xterm-256color (codex-tui; 0.178.0)')

    // Switch the shell to built-in zsh (index 2) and fish (index 3)
    const shellSelect = w.get('[data-testid="codex-settings-ua-shell"]')
    await shellSelect.setValue('2')
    expect(settings.value().user_agent).toBe('codex-tui/0.178.0 (Debian 12.0.0; x86_64) zsh (codex-tui; 0.178.0)')
    await shellSelect.setValue('3')
    expect(settings.value().user_agent).toBe('codex-tui/0.178.0 (Debian 12.0.0; x86_64) fish (codex-tui; 0.178.0)')

    // Pick custom shell option (last option in the Linux shell list = index 12) and enter a custom token
    await shellSelect.setValue('12')
    const customShell = w.get('[data-testid="codex-settings-ua-shell-custom"]')
    await customShell.setValue('Tabby/1.0.215')
    expect(settings.value().user_agent).toBe('codex-tui/0.178.0 (Debian 12.0.0; x86_64) Tabby/1.0.215 (codex-tui; 0.178.0)')

    await input(w, 'originator').setValue('codex_exec')
    const want = {
      user_agent: 'codex_exec/0.178.0 (Debian 12.0.0; x86_64) Tabby/1.0.215 (codex_exec; 0.178.0)',
      originator: 'codex_exec',
      session_pool_size: 4,
      session_ttl_minutes: 240,
      turn_pool_size: 5,
      turn_ttl_minutes: 10,
      native_websocket: true,
      ws_max_connections: 8
    }
    expect(settings.value()).toEqual(want)
    expect(await settings.save()).toBe(true)
    expect(core.puts).toEqual([want])
  })

  it('refuses to save a User-Agent whose system is not Linux, saying why', async () => {
    const { w, core, settings } = await mountSettings({})
    await input(w, 'user-agent').setValue('codex-tui/0.178.0 (Mac OS 15.5.0; arm64) Apple_Terminal/455 (codex-tui; 0.178.0)')
    expect(await settings.save()).toBe(false)
    expect(core.puts).toEqual([])
    expect(w.text()).toContain('agent.notLinux')
  })
})

// One case per constraint of the settings: the value the form saves and
// whether it lets it be saved.
describe('CodexSettings rules', () => {
  const cases: Array<{ name: string; set: M; ok: boolean }> = [
    { name: 'defaults', set: {}, ok: true },
    { name: 'both set', set: { user_agent: 'sup2api-codex/0.2.0 (Ubuntu 24.4.0; x86_64)', originator: 'codex_cli_rs' }, ok: true },
    { name: 'a tab is allowed', set: { user_agent: 'a\tb (Debian 13.0.0; x86_64)' }, ok: true },
    { name: 'a Linux preset', set: { user_agent: 'codex-tui/0.178.0 (Fedora 41.0.0; x86_64) gnome-terminal (codex-tui; 0.178.0)' }, ok: true },
    { name: 'a macOS User-Agent', set: { user_agent: 'codex-tui/0.178.0 (Mac OS 15.5.0; arm64) Apple_Terminal/455 (codex-tui; 0.178.0)' }, ok: false },
    { name: 'a Windows User-Agent', set: { user_agent: 'codex_cli_rs/0.178.0 (Windows 10.0.26100; x86_64) WindowsTerminal' }, ok: false },
    { name: 'a User-Agent without a system', set: { user_agent: 'sup2api-codex/0.2.0' }, ok: false },
    { name: 'a line break in the User-Agent', set: { user_agent: 'a\nb' }, ok: false },
    { name: 'a NUL in the originator', set: { originator: 'a\u0000' }, ok: false },
    { name: 'DEL in the originator', set: { originator: 'a\u007f' }, ok: false },
    { name: 'a unit separator in the User-Agent', set: { user_agent: '\u001f' }, ok: false },
    // Kept as it is; the plugin's ValidateSettings refuses it (code unknown).
    { name: 'a key the form does not know', set: { other: 'x' }, ok: true },
    { name: 'pool size disabled (0)', set: { session_pool_size: 0 }, ok: true },
    { name: 'pool size max (64)', set: { session_pool_size: 64 }, ok: true },
    { name: 'pool size negative', set: { session_pool_size: -1 }, ok: false },
    { name: 'pool size over 64', set: { session_pool_size: 65 }, ok: false },
    { name: 'ttl min (5)', set: { session_ttl_minutes: 5 }, ok: true },
    { name: 'ttl max (1440)', set: { session_ttl_minutes: 1440 }, ok: true },
    { name: 'ttl below 5', set: { session_ttl_minutes: 4 }, ok: false },
    { name: 'ttl over 1440', set: { session_ttl_minutes: 1441 }, ok: false },
    { name: 'turn pool size disabled (0)', set: { turn_pool_size: 0 }, ok: true },
    { name: 'turn pool size max (64)', set: { turn_pool_size: 64 }, ok: true },
    { name: 'turn pool size negative', set: { turn_pool_size: -1 }, ok: false },
    { name: 'turn pool size over 64', set: { turn_pool_size: 65 }, ok: false },
    { name: 'turn ttl min (1)', set: { turn_ttl_minutes: 1 }, ok: true },
    { name: 'turn ttl max (1440)', set: { turn_ttl_minutes: 1440 }, ok: true },
    { name: 'turn ttl below 1', set: { turn_ttl_minutes: 0 }, ok: false },
    { name: 'turn ttl over 1440', set: { turn_ttl_minutes: 1441 }, ok: false },
    { name: 'native WebSocket off', set: { native_websocket: false }, ok: true },
    { name: 'native WebSocket not a boolean', set: { native_websocket: 'yes' }, ok: false },
    { name: 'ws connections min (1)', set: { ws_max_connections: 1 }, ok: true },
    { name: 'ws connections max (1024)', set: { ws_max_connections: 1024 }, ok: true },
    { name: 'ws connections below 1', set: { ws_max_connections: 0 }, ok: false },
    { name: 'ws connections over 1024', set: { ws_max_connections: 1025 }, ok: false }
  ]
  for (const c of cases) {
    it(c.name, async () => {
      const { settings } = await mountSettings({})
      for (const [k, v] of Object.entries(c.set)) settings.set(k, v)
      expect(settings.value()).toEqual({
        user_agent: '',
        originator: '',
        session_pool_size: 4,
        session_ttl_minutes: 240,
        turn_pool_size: 5,
        turn_ttl_minutes: 10,
        native_websocket: true,
        ws_max_connections: 8,
        ...c.set
      })
      expect(await settings.validate()).toBe(c.ok)
    })
  }
})
