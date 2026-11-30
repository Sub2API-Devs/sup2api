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
    })

    await w.get('[data-testid="grok-build-settings-client-version"]').setValue('1.0.46')
    await w.get('[data-testid="grok-build-settings-client-identifier"]').setValue('grok-shell')
    expect(await settings.save()).toBe(true)
    expect(core.puts).toEqual([
      {
        client_version: '1.0.46',
        client_identifier: 'grok-shell',
        user_agent: '',
      },
    ])
  })

  it('rejects control characters in client_version, client_identifier, and user_agent', async () => {
    for (const field of ['client_version', 'client_identifier', 'user_agent'] as const) {
      const { settings } = await mountSettings({})
      settings.set(field, 'bad\nvalue')
      expect(await settings.validate()).toBe(false)
    }
  })
})
