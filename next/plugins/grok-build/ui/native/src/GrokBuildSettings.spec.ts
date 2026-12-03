/// <reference types="vite/client" />
import { afterEach, describe, expect, it } from 'vitest'
import { checkMessages, cleanup, mountSettings as mount } from '@sub2api/ui/testing'
import GrokBuildSettings from './GrokBuildSettings.vue'
import { setHost } from './host'
import messages from './messages'

type M = Record<string, unknown>

const mountSettings = (values: M = {}, granted = ['plugin:manage']) =>
  mount(GrokBuildSettings, { plugin: 'grok_build', setHost, values, granted })

afterEach(cleanup)

describe('GrokBuildSettings & messages', () => {
  checkMessages(messages, {
    sources: import.meta.glob<string>(['./*.vue', './*.ts', '!./*.spec.ts', '!./messages.ts'], {
      query: '?raw',
      import: 'default',
      eager: true,
    }),
    dynamic: ['tabs.'],
  })

  it('exposes no plugin-level base_url and saves identity overrides', async () => {
    const { w, core, settings } = await mountSettings({})
    expect(w.find('[data-testid="grok-build-settings-base-url"]').exists()).toBe(false)
    expect(settings.value()).toEqual({
      client_version: '',
      client_identifier: '',
      user_agent: '',
      session_pool_size: 4,
      session_ttl_minutes: 240,
    })

    await w.get('[data-testid="grok-build-settings-client-version"]').setValue('1.0.46')
    await w.get('[data-testid="grok-build-settings-client-identifier"]').setValue('grok-shell')
    await w.get('[data-testid="grok-build-settings-session-pool-size"]').setValue('6')
    await w.get('[data-testid="grok-build-settings-session-ttl-minutes"]').setValue('180')
    expect(await settings.save()).toBe(true)
    expect(core.puts).toEqual([
      {
        client_version: '1.0.46',
        client_identifier: 'grok-shell',
        user_agent: '',
        session_pool_size: 6,
        session_ttl_minutes: 180,
      },
    ])
  })

  it('rejects control characters in identity fields and out-of-range pool settings', async () => {
    for (const field of ['client_version', 'client_identifier', 'user_agent'] as const) {
      const { settings } = await mountSettings({})
      settings.set(field, 'bad\nvalue')
      expect(await settings.validate()).toBe(false)
    }
    for (const bad of [
      { session_pool_size: -1 },
      { session_pool_size: 65 },
      { session_ttl_minutes: 4 },
      { session_ttl_minutes: 1441 },
    ]) {
      const { settings } = await mountSettings({})
      for (const [k, v] of Object.entries(bad)) settings.set(k, v)
      expect(await settings.validate()).toBe(false)
    }
  })
})
