import type { PluginHost } from '@sub2api/host'
import { createHubMessages, type HubMessages } from './hubMessages'

/** What the shared components need of the plugin that shows them. */
export interface HubUi extends HubMessages {
  host: () => PluginHost
  t: (key: string, params?: Record<string, unknown>) => string
  /** Class names with the plugin's prefix (CONTRACTS §23.4): cls('row', 'grow') is "acme-row acme-grow". */
  cls: (...names: string[]) => string
  /** A data-testid with the plugin's prefix. */
  id: (name: string) => string
}

/** Create it once, at module level: the host is asked for when a component is shown. README.md lists what it needs. */
export function createHubUi(useHost: () => PluginHost, prefix: string): HubUi {
  return {
    ...createHubMessages(useHost),
    host: useHost,
    t: (key, params) => (params ? useHost().t(key, params) : useHost().t(key)),
    cls: (...names) => names.map((name) => `${prefix}-${name}`).join(' '),
    id: (name) => `${prefix}-${name}`
  }
}
