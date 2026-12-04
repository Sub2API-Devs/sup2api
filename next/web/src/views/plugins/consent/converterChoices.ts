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

/** How the card shows a converter: a choice to make, a side that stays the owner's, the plugin's own, or one already in use. */
export type ConverterKind = 'choose' | 'shadowed' | 'own' | 'in_use'

export function converterKind(c: ReviewConverter, pluginKey: string): ConverterKind {
  if (!c.duplicate) return 'own'
  if (c.current_provider === pluginKey) return 'in_use'
  return c.side === 'inbound' && c.choices.includes('replace') ? 'choose' : 'shadowed'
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
   * What the consent carries. Replacing a built-in converter asks once
   * more: null when the administrator backs out (nothing is sent, the
   * choices stay), confirm_builtin only once confirmed.
   */
  async function confirmed(): Promise<ConverterChoices | null> {
    if (!replaced.value.length) return {}
    const converter_choices = Object.fromEntries(replaced.value.map((c) => [choiceKey(c), 'replace' as const]))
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
