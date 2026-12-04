// The converters a reviewed version declares and what the administrator
// answers for them (design #25 §UB.3): a duplicate inbound side is kept or
// replaced, everything else is only shown. The answers travel in the
// consent ("<protocol>/<side>" → replace; a side left out is kept), and
// replacing a converter of the core's is confirmed once more.
import { computed, reactive, watch, type Ref } from 'vue'
import { confirm } from '@sub2api/ui'
import type { ConverterChoiceOption, ConverterChoices, PluginReview, ReviewConverter } from '@/api/types'
import { i18n, lt } from '@/i18n'
import { asArray } from '../pluginUtil'

export const CORE_PROVIDER = 'core'

export const choiceKey = (c: Pick<ReviewConverter, 'protocol' | 'side'>) => `${c.protocol}/${c.side}`

/**
 * How the card shows a converter, as the server will treat it:
 * - choose: another provider holds the inbound side, keep it or replace it;
 * - pending: nobody holds the inbound side, the plugin's waits to be switched on;
 * - shadowed: an outbound side that is its owner's only;
 * - own: the plugin's own protocol, in force once installed;
 * - replaced: the plugin's own protocol, held by another provider now;
 * - in_use: the plugin's converter holds the side already.
 */
export type ConverterKind = 'choose' | 'pending' | 'shadowed' | 'own' | 'replaced' | 'in_use'

export function converterKind(c: ReviewConverter, pluginKey: string): ConverterKind {
  if (c.current_provider === pluginKey) return 'in_use'
  if (c.owner === pluginKey) return c.current_provider ? 'replaced' : 'own'
  if (!c.choices.includes('replace')) return 'shadowed'
  return c.current_provider ? 'choose' : 'pending'
}

/** The lines of the second confirmation: each replaced built-in converter with what it touches. */
function builtinLines(list: ReviewConverter[]): string {
  const { t } = i18n.global
  const sep = t('plugins.listSep')
  return list
    .flatMap((c) => {
      const endpoints = asArray<string>(c.impact?.endpoints)
      return [
        t('pluginInstall.converters.confirmItem', { protocol: c.protocol, endpoints: endpoints.length, accounts: c.impact?.accounts ?? 0 }),
        ...(endpoints.length ? ['  ' + t('pluginInstall.converters.confirmEndpoints', { list: endpoints.join(sep) })] : []),
        ...asArray(c.impact?.account_types).map((a) => '  ' + t('pluginInstall.converters.confirmAccountType', { label: lt(a.label) || a.type, accounts: a.accounts }))
      ]
    })
    .join('\n')
}

export function useConverterChoices(review: Ref<PluginReview | null>) {
  const choices = reactive<Record<string, ConverterChoiceOption>>({})
  const converters = computed(() => asArray<ReviewConverter>(review.value?.converters))
  const choosable = computed(() => converters.value.filter((c) => converterKind(c, review.value?.plugin_key ?? '') === 'choose'))
  const replaced = computed(() => choosable.value.filter((c) => choices[choiceKey(c)] === 'replace'))
  // A version approved before keeps the answers of that consent, and an
  // enable or an upgrade saying nothing lets them stand: there every side
  // that takes an answer is sent as the page shows it, a kept one too
  // (and a side nobody holds, which the page says waits: keep).
  const answerable = computed(() => converters.value.filter((c) => c.choices.includes('replace')))
  const sent = computed(() => (review.value?.consent_status === 'approved' ? answerable.value : replaced.value))
  const builtinReplaced = computed(() => replaced.value.filter((c) => c.builtin))

  // A review loaded again starts from its own defaults.
  watch(
    choosable,
    (list) => {
      for (const k of Object.keys(choices)) delete choices[k]
      for (const c of list) choices[choiceKey(c)] = c.default_choice
    },
    { immediate: true }
  )

  /**
   * What the consent carries (only the sides replaced; for a version
   * approved before, every side asked about). Replacing a built-in converter asks once
   * more: null when the administrator backs out (nothing is sent, the
   * choices stay), confirm_builtin only once confirmed.
   */
  async function confirmed(): Promise<ConverterChoices | null> {
    if (!sent.value.length) return {}
    const converter_choices = Object.fromEntries(sent.value.map((c) => [choiceKey(c), choices[choiceKey(c)] ?? ('keep' as const)]))
    if (!builtinReplaced.value.length) return { converter_choices }
    const { t } = i18n.global
    const ok = await confirm({
      title: t('pluginInstall.converters.confirmTitle'),
      message: `${t('pluginInstall.converters.confirmBody')}\n${builtinLines(builtinReplaced.value)}`,
      confirmText: t('pluginInstall.converters.confirmOk'),
      danger: true
    })
    return ok ? { converter_choices, confirm_builtin: true } : null
  }

  return { converters, choices, confirmed }
}
