// The converters a plugin declares, as its list row, its detail page and the
// dialogs that disable or uninstall it show them (design #25 §UB.4).
import { useI18n } from 'vue-i18n'
import type { PluginAnswerMode, PluginConverter, ProtocolInfo } from '@/api/types'
import { useOptionalT } from '@/composables/optionalText'
import { useProtocolLabels } from '@/views/accounts/protocols/protocolLabels'
import { useProviderNames } from '@/views/protocols/providerNames'

/** Where a plugin's converters are listed. */
export const convertersPath = (key: string) => `/plugins/${encodeURIComponent(key)}?tab=converters`

/** Where a protocol's converters are managed. */
export const protocolPath = (protocol: string) => ({ path: '/protocols', query: { protocol } })

type Converters = ReadonlyArray<PluginConverter> | null | undefined

/** The converters not in force. */
export const inactiveConverters = (cs: Converters) => (cs ?? []).filter((c) => c.state === 'inactive')

/**
 * The converters that need a look: not in force for a reason other than the
 * plugin being disabled, which its status already says (a chosen converter
 * waits for the same thing).
 */
const WAITING_ON_ENABLE = new Set(['plugin_disabled', 'chosen_not_enabled'])
export const pendingConverters = (cs: Converters) => inactiveConverters(cs).filter((c) => !WAITING_ON_ENABLE.has(c.reason ?? ''))

/** The converters serving in place of a protocol's owner: the side goes back to the owner once the plugin stops. */
export const replacingConverters = (cs: Converters) => (cs ?? []).filter((c) => c.state === 'replaced')

/** The plugin writes the answers of an account type itself. */
export const answersItself = (p: { answer_modes?: PluginAnswerMode[] | null }) => !!p.answer_modes?.some((m) => m.answer === 'plugin')

/** A protocol a plugin owns that accounts open through a conversion, with how many do. */
export interface OrphanedProtocol {
  protocol: string
  label: ProtocolInfo['label']
  accounts: number
}

/** The protocols of owner that accounts open (ticked, or by a model rule): without the plugin nothing converts them. */
export function orphanedProtocols(protocols: ReadonlyArray<ProtocolInfo>, owner: string): OrphanedProtocol[] {
  return protocols
    .filter((p) => p.owner === owner)
    .map((p) => ({ protocol: p.protocol, label: p.label, accounts: p.accounts.extra + p.accounts.model_rule }))
    .filter((p) => p.accounts > 0)
}

/** The texts of a plugin's converters. */
export function useConverterText() {
  const { t } = useI18n()
  const tr = useOptionalT()
  const { protocolName } = useProtocolLabels()
  // The core and plugins by their names, as the protocols page names them.
  const { providerName, ownerName } = useProviderNames()

  const sideName = (c: Pick<PluginConverter, 'side'>) => tr(`plugins.converters.side.${c.side}`, undefined, c.side)
  /** Why a converter is not in force (the protocols page's texts); a code the console does not know is shown as it is. */
  const reasonText = (reason: string | undefined) => (reason ? tr(`protocols.reasons.${reason}`, undefined, reason) : '')
  const stateText = (c: PluginConverter) => t(`plugins.converters.state.${c.state}`, { owner: ownerName(c.owner) })
  /** One line per converter that needs a look: "{protocol} {side}: {reason}". */
  const inactiveLines = (cs: Converters) => pendingConverters(cs).map((c) => `${protocolName(c.protocol)} ${sideName(c)}${t('plugins.colon')}${reasonText(c.reason)}`)
  /** Protocols named together. */
  const protocolList = (protocols: ReadonlyArray<string>) => [...new Set(protocols)].map((p) => protocolName(p)).join(t('plugins.listSep'))
  /** What disabling or uninstalling the plugin gives back to the owners, '' when it replaces nobody. */
  const revertText = (cs: Converters, on: 'disable' | 'uninstall') => {
    const replaced = replacingConverters(cs)
    return replaced.length ? t(`plugins.converters.revertOn.${on}`, { list: protocolList(replaced.map((c) => c.protocol)) }) : ''
  }

  return { protocolName, sideName, reasonText, providerName, ownerName, stateText, inactiveLines, protocolList, revertText }
}
