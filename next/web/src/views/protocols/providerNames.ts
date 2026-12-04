// Display names of the providers and owners of converters: the core, or a
// plugin by its name (its id while the name is not known).
import { useI18n } from 'vue-i18n'
import { useAccountTypes } from '@/views/accounts/accountTypes'
import { displayPluginId } from '@/views/plugins/pluginId'
import { CORE } from './protocols'

export function useProviderNames() {
  const { t } = useI18n()
  const types = useAccountTypes()
  void types.load()

  const pluginName = (id: string) => {
    const name = types.pluginName(id)
    return name === id ? displayPluginId(id) : name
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
