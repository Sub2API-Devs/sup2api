import { describe, expect, it } from 'vitest'
import { changedSettings, readRemoteSettings } from './useHubPluginSettings'

const DEFAULTS = { name: '', size: 4, on: true, hosts: ['a'] as string[] }

describe('the settings a Hub owns', () => {
  it('lists those the Hub did not report, or reported as something else', () => {
    expect(readRemoteSettings({ name: 'x', size: '9', hosts: null, extra: 1 }, DEFAULTS)).toEqual({
      settings: { name: 'x', size: 4, on: true, hosts: [] },
      missing: ['size', 'on']
    })
    expect(readRemoteSettings(null, DEFAULTS).missing).toEqual(['name', 'size', 'on', 'hosts'])
  })

  it('sends only what was edited, never a read-only one', () => {
    expect(changedSettings(DEFAULTS, { ...DEFAULTS, hosts: ['a'] })).toEqual({})
    expect(changedSettings(DEFAULTS, { name: 'n', size: 0, on: true, hosts: ['b'] }, ['name'])).toEqual({ size: 0, hosts: ['b'] })
  })
})
