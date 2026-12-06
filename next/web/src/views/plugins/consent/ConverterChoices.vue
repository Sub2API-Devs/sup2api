<script setup lang="ts">
// The converters a reviewed version declares (design #25 §UB.3). A
// duplicate inbound side asks: keep the current converter or replace it
// with the plugin's; the rest only says what installing does. Rendered
// only when the version declares any.
import { useI18n } from 'vue-i18n'
import { SAlert, SCard, SHint, SIcon, SRadioGroup } from '@sub2api/ui'
import type { ConverterChoiceOption, ConverterWarning, ReviewConverter } from '@/api/types'
import { asArray } from '../pluginUtil'
import { useProviderNames } from '@/views/protocols/providerNames'
import { choiceKey, converterKind } from './converterChoices'

const props = defineProps<{ converters: ReviewConverter[]; pluginKey: string; choices: Record<string, ConverterChoiceOption>; warnings?: ConverterWarning[]; unsaved?: boolean }>()
const emit = defineEmits<{ choose: [key: string, choice: ConverterChoiceOption] }>()
const { t } = useI18n()
const { providerName } = useProviderNames()

const kindOf = (c: ReviewConverter) => converterKind(c, props.pluginKey)
/** The provider holding the side now; '' when nobody does. */
const currentOf = (c: ReviewConverter) => (c.current_provider ? providerName(c.current_provider) : '')
const sideOf = (c: ReviewConverter) => t(`pluginInstall.converters.side.${c.side}`)
const endpointsOf = (c: ReviewConverter) => asArray<string>(c.impact?.endpoints)
const optionsOf = (c: ReviewConverter) => [
  { value: 'keep', label: t('pluginInstall.converters.keep', { current: currentOf(c) }) },
  { value: 'replace', label: t('pluginInstall.converters.replace') }
]
/** A side nobody holds: the server's own words for it when the review has them. */
const pendingOf = (c: ReviewConverter) =>
  props.warnings?.find((w) => w.code === 'converter_duplicate' && w.protocol === c.protocol && w.side === c.side)?.message || t('pluginInstall.converters.pending', { protocol: c.protocol })
const shadowedOf = (c: ReviewConverter) =>
  c.current_provider ? t('pluginInstall.converters.duplicateOutbound', { protocol: c.protocol, current: currentOf(c) }) : t('pluginInstall.converters.ownerOnly', { protocol: c.protocol })
/** The line of a side with nothing to answer. */
const LINES = { own: 'pluginInstall.converters.own', in_use: 'pluginInstall.converters.inUse', replaced: 'pluginInstall.converters.ownReplaced' } as const
const lineOf = (c: ReviewConverter) => t(LINES[kindOf(c) as keyof typeof LINES], { protocol: c.protocol, side: sideOf(c), current: currentOf(c) })
const replacing = (c: ReviewConverter) => props.choices[choiceKey(c)] === 'replace'
const choose = (c: ReviewConverter, v: unknown) => emit('choose', choiceKey(c), v === 'replace' ? 'replace' : 'keep')
</script>

<template>
  <SCard v-if="converters.length" :title="t('pluginInstall.converters.title')" class="mt-4" data-testid="consent-converters">
    <SHint class="mb-3">{{ t('pluginInstall.converters.count', { n: converters.length }, converters.length) }}</SHint>
    <div class="space-y-2 text-sm">
      <template v-for="c in converters" :key="choiceKey(c)">
        <SAlert
          v-if="kindOf(c) === 'choose'"
          tone="warning"
          :title="t('pluginInstall.converters.duplicateInbound', { protocol: c.protocol, current: currentOf(c) })"
          :data-converter="choiceKey(c)"
        >
          <SRadioGroup :model-value="choices[choiceKey(c)]" :options="optionsOf(c)" :aria-label="c.protocol" class="mt-1" @update:model-value="(v) => choose(c, v)" />
          <details class="mt-1 pl-6 text-xs" data-testid="converter-impact">
            <summary class="cursor-pointer">{{ t('pluginInstall.converters.replaceImpact', { endpoints: endpointsOf(c).length, accounts: c.impact?.accounts ?? 0 }) }}</summary>
            <code v-for="e in endpointsOf(c)" :key="e" class="mr-2 font-mono">{{ e }}</code>
          </details>
          <p v-if="c.builtin && replacing(c)" class="mt-1 pl-6 text-xs font-medium text-danger-600 dark:text-danger-400" data-testid="converter-builtin-note">
            {{ t('pluginInstall.converters.builtinNote') }}
          </p>
        </SAlert>
        <SAlert v-else-if="kindOf(c) === 'pending'" tone="info" dense :data-converter="choiceKey(c)">{{ pendingOf(c) }}</SAlert>
        <SAlert v-else-if="kindOf(c) === 'shadowed'" tone="neutral" dense :data-converter="choiceKey(c)">{{ shadowedOf(c) }}</SAlert>
        <p v-else class="flex items-center gap-1.5" :data-converter="choiceKey(c)">
          <SIcon v-if="kindOf(c) !== 'replaced'" name="check" class="h-4 w-4 text-emerald-500" />
          {{ lineOf(c) }}
        </p>
      </template>
    </div>
    <SAlert v-if="unsaved && converters.some((c) => kindOf(c) === 'choose')" tone="warning" dense class="mt-3" data-testid="converter-unsaved">{{ t('pluginInstall.converters.unsaved') }}</SAlert>
    <SHint size="xs" class="mt-3">{{ t('pluginInstall.converters.later') }}</SHint>
  </SCard>
</template>
