import type { PluginHost } from '@sub2api/host'
import type { AccountCreateDefaults, AccountCreateDefaultsHook } from '@sub2api/ui'

// A native entry with createDefaults (UI 4.4): models for type "a", a throw for "boom", nothing else otherwise.
export function register(host: PluginHost) {
  host.registerComponent('DefaultsForm', { name: 'DefaultsForm', render: () => null })
}

export const createDefaults: AccountCreateDefaultsHook = (at): AccountCreateDefaults | undefined => {
  if (at.type === 'boom') throw new Error('boom')
  if (at.type === 'list') return [] as unknown as AccountCreateDefaults
  return at.type === 'a' ? { models: ['m'] } : undefined
}
