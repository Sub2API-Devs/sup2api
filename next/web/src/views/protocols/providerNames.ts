// Display names of the providers and owners of converters: the core, or a
// plugin by its name (its id while the name is not known). The names come
// from GET /plugins (every page of it) and are asked for when the first
// plugin is named: a view that names none (a usage list without converters)
// sends nothing. The pages naming providers open without plugin:read too
// (usage, accounts): there nothing is asked and the ids are shown.
import { ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { isApiError } from '@sub2api/host'
import type { LText, PluginSummary } from '@/api/types'
import { fetchAllPages } from '@/composables/lookups'
import { lt } from '@/i18n'
import { useAuthStore } from '@/stores/auth'
import { displayPluginId } from '@/views/plugins/pluginId'
import { CORE } from './protocols'

/** The plugins' names by key, shared by every caller. */
const plugins = ref(new Map<string, LText>())
let pending: Promise<void> | null = null

/** GET /plugins needs it. */
const PLUGIN_READ = 'plugin:read'

/**
 * Loads the names once, for a caller that may read the plugins. A failed
 * load is tried again by the next caller, a refused one (403) is not: the
 * answer would be the same.
 */
function load() {
  if (!useAuthStore().has(PLUGIN_READ)) return
  pending ??= fetchAllPages<PluginSummary>('/plugins')
    .then((list) => {
      plugins.value = new Map(list.map((p) => [p.key, p.name]))
    })
    .catch((e) => {
      if (!(isApiError(e) && e.status === 403)) pending = null
    })
}

/** Forgets the names and a refusal (specs). */
export function resetProviderNames() {
  plugins.value = new Map()
  pending = null
}

export function useProviderNames() {
  const { t } = useI18n()

  const pluginName = (id: string) => {
    load()
    return lt(plugins.value.get(id)) || displayPluginId(id)
  }
  /** A converter's provider: "Built-in" for the core's. */
  const providerName = (id: string) => (id === CORE ? t('protocols.provider.builtin') : pluginName(id))
  /** A provider with the version of its plugin; the core's has none. */
  const versioned = (c: { provider: string; version?: string }) => (c.version ? `${providerName(c.provider)} v${c.version}` : providerName(c.provider))
  /** A protocol's owner: "Core", a plugin, or nobody. */
  const ownerName = (id: string) => (id === CORE ? t('protocols.owner.core') : id ? pluginName(id) : t('protocols.owner.none'))
  /** The page of a plugin; none for the core. */
  const pluginPath = (id: string) => (id && id !== CORE ? `/plugins/${encodeURIComponent(id)}` : undefined)

  return { providerName, versioned, ownerName, pluginPath }
}
