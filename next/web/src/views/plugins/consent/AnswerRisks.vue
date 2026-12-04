<script setup lang="ts">
// What a reviewed version does to the answers clients receive (design #25
// §UB.3, §UB.6): it writes them itself for some account types, or converts
// them. The card looks like NewRiskAck and has an acknowledgement of its
// own, asked for only while a high risk is new to this version. Rendered
// only when the review names such a risk.
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { SBadge, SCard, SCheckbox, SHint } from '@sub2api/ui'
import type { PluginReview, ReviewRisk } from '@/api/types'
import { lt } from '@/i18n'
import { usePlatforms } from '@/composables/platforms'
import { accountTypesOf, asArray } from '../pluginUtil'
import RiskDot from '../parts/RiskDot.vue'

/** lacksPermission: the console permission approving these risks takes and the caller lacks; '' when they have it. */
const props = defineProps<{ review: PluginReview; risks: ReviewRisk[]; askAck: boolean; modelValue: boolean; lacksPermission?: string }>()
const emit = defineEmits<{ 'update:modelValue': [v: boolean] }>()
const { t } = useI18n()
const catalog = usePlatforms()
const sep = computed(() => t('plugins.listSep'))

/** The account types whose answers the plugin writes, each with its platform. */
const pluginAnswered = computed(() => {
  const types = accountTypesOf(props.review)
  return asArray(props.review.answer_modes)
    .filter((m) => m.answer === 'plugin')
    .map((m) => `${lt(types.find((a) => a.id === m.account_type)?.label) || m.account_type} · ${catalog.label(m.platform)}`)
})
const protocols = computed(() => [...new Set(asArray(props.review.converters).map((c) => c.protocol))])

/** The explanation under a risk: who it concerns and what follows from it. */
const DETAILS: Record<string, () => { list: string; hint: string }> = {
  answer_plugin: () => ({ list: t('pluginInstall.answer.accountTypes', { list: pluginAnswered.value.join(sep.value) }), hint: t('pluginInstall.answer.pluginHint') }),
  converter: () => ({ list: t('pluginInstall.answer.protocols', { list: protocols.value.join(sep.value) }), hint: t('pluginInstall.answer.converterHint') })
}
const TITLES: Record<string, string> = { answer_plugin: 'pluginInstall.answer.plugin', converter: 'pluginInstall.answer.converter' }
/** A level the console does not know is shown as the gravest. */
const LEVELS = ['high', 'medium', 'low'] as const
type Level = (typeof LEVELS)[number]
const levelOf = (r: ReviewRisk): Level => LEVELS.find((l) => l === r.level) ?? 'high'
/** The card is as grave as the gravest risk it lists. */
const level = computed(() => LEVELS.find((l) => props.risks.some((r) => levelOf(r) === l)) ?? 'high')
const TONES = { high: 'danger', medium: 'warning', low: 'success' } as const
const GROUNDS: Record<Level, string> = {
  high: 'bg-danger-50 dark:bg-danger-900/20',
  medium: 'bg-warning-50 dark:bg-warning-900/20',
  low: 'bg-gray-50 dark:bg-gray-800/40'
}
const titleOf = (r: ReviewRisk) => (TITLES[r.code] ? t(TITLES[r.code]) : r.message)
</script>

<template>
  <SCard v-if="risks.length" :class="['mt-4', level === 'high' && '!border-danger-300 dark:!border-danger-800']" data-testid="consent-answer-risks">
    <template #title>
      <h3 class="flex items-center gap-2 text-sm font-semibold">
        {{ t('pluginInstall.answer.title') }}
        <SBadge :tone="TONES[level]" data-testid="consent-answer-level">{{ t(`plugins.risk.${level}`) }}</SBadge>
      </h3>
    </template>
    <ul class="space-y-1.5">
      <li v-for="r in risks" :key="r.code" :class="['rounded-lg px-3 py-2 text-sm', GROUNDS[levelOf(r)]]" :data-answer-risk="r.code" :data-level="levelOf(r)">
        <div class="flex flex-wrap items-center gap-2">
          <RiskDot :risk="levelOf(r)" />
          <span class="font-medium">{{ titleOf(r) }}</span>
          <SBadge v-if="r.new" tone="danger">{{ t('plugins.consent.diffAdded') }}</SBadge>
        </div>
        <div class="mt-1 pl-4 text-xs">{{ DETAILS[r.code]?.().list }}</div>
        <SHint size="xs" class="pl-4">{{ DETAILS[r.code]?.().hint }}</SHint>
      </li>
    </ul>
    <p v-if="lacksPermission" class="mt-3 text-xs text-warning-700 dark:text-warning-300" data-testid="consent-answer-need-permission">
      {{ t('plugins.consent.needPermission', { perm: lacksPermission }) }}
    </p>
    <SCheckbox
      v-if="askAck"
      class="mt-3"
      :model-value="modelValue"
      :label="t('pluginInstall.answer.ack')"
      data-testid="consent-answer-ack"
      @update:model-value="(v) => emit('update:modelValue', v)"
    />
  </SCard>
</template>
