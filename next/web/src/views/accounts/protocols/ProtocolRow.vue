<script setup lang="ts">
// One protocol of the protocol card: ticked, the account takes requests on
// it, passed through when it is native, converted to the upstream protocol
// otherwise; the button on the right says which models it serves (all by
// default) and folds out a panel to choose them.
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { SBadge, SButton, SCheckbox, SChip, SSegmented, STagInput } from '@sub2api/ui'
import ConversionGradeBadge from '@/components/ConversionGradeBadge.vue'
import type { ProtocolColumn } from './protocolBinding'
import { useProtocolLabels } from './protocolLabels'
import ConversionNotes from './ConversionNotes.vue'
import type { Scope } from './protocolScope'
import type { ProtocolScope } from './useProtocolScope'

const props = defineProps<{
  column: ProtocolColumn
  scope: ProtocolScope
  models: string[]
  mapping?: Record<string, string>
  disabled?: boolean
  /** Shown under the native protocol it converts into: the target goes unsaid. */
  nested?: boolean
}>()
/** Native protocols and capabilities serve every model the upstream takes; the models are chosen only for a conversion or a limit already saved. */
const { t, te } = useI18n()
const labels = useProtocolLabels()
const open = ref(false)

const c = computed(() => props.column)
const current = computed(() => props.scope.scopeOf(c.value))
const on = computed(() => current.value !== 'off')
const served = computed(() => props.scope.served(c.value))
const summary = computed(() => (current.value === 'some' ? t('accounts.protocols.scope.nModels', { n: served.value.length }) : t('accounts.protocols.scope.all')))
const scopes = computed(() => (['all', 'some'] as Scope[]).map(value => ({ value, label: t(`accounts.protocols.scope.${value}`) })))
const capability = computed(() => !!props.scope.targetOf(c.value) && !props.nested && c.value.via !== 'native')
const pickable = computed(() => on.value && ((c.value.via !== 'native' && !capability.value) || current.value === 'some'))
/** What a row ticking several protocols covers ("generation + edits"), when the console names it. */
const mergedNote = computed(() => { const k = `accounts.protocols.scope.merged.${c.value.key.replace('.', '_')}`; return c.value.ids.length > 1 && te(k) ? t(k) : '' })
const thirdParty = computed(() => !!(c.value.conversion?.inbound.third_party || c.value.conversion?.outbound.third_party))
const toggle = (m: string, pick: boolean) => props.scope.setModels(c.value, pick ? [...served.value, m] : served.value.filter(x => x !== m))
function tick(pick: boolean) {
  props.scope.setScope(c.value, pick ? 'all' : 'off')
  if (!pick) open.value = false
}
</script>

<template>
  <li class="py-2" :class="nested ? 'pl-11 pr-4' : 'px-4'" :data-protocol="c.key">
    <div class="flex flex-wrap items-center gap-x-3 gap-y-1">
      <SCheckbox :model-value="on" :disabled="disabled" :label="labels.columnName(c)" class="min-w-[12rem]" :class="[nested ? '' : 'font-semibold', on ? '' : 'text-fg-muted']" @update:model-value="tick" />
      <span v-if="mergedNote" class="text-xs text-fg-muted">{{ mergedNote }}</span>
      <span v-if="c.via === 'native'" class="text-xs text-fg-subtle">{{ t('accounts.protocols.scope.passthrough') }}</span>
      <span v-else-if="capability" class="text-xs text-fg-subtle">{{ t('accounts.protocols.scope.served', { target: labels.targetName(c) }) }}</span>
      <template v-else>
        <span class="text-xs text-fg-subtle">{{ nested ? t('accounts.protocols.scope.converted') : t('accounts.protocols.scope.convertTo', { target: labels.targetName(c) }) }}</span>
        <ConversionGradeBadge :grade="c.grade" size="xs" />
        <SBadge v-if="c.conversion?.suggested" tone="info" size="xs">{{ t('accounts.protocols.extra.suggested') }}</SBadge>
        <SBadge v-if="thirdParty" tone="warning" size="xs">{{ t('accounts.protocols.extra.thirdParty') }}</SBadge>
      </template>
      <SButton v-if="pickable" size="xs" class="ml-auto" :variant="current === 'all' ? 'ghost' : 'secondary'" :disabled="disabled" data-testid="protocol-models" @click="open = !open">{{ summary }} ▾</SButton>
    </div>
    <ConversionNotes v-if="on && c.conversion && !capability" :conversion="c.conversion" class="mt-1 pl-7" />
    <div v-if="pickable && open" class="ml-7 mt-2 space-y-2 rounded-lg bg-surface-2 p-3" data-testid="protocol-models-panel">
      <SSegmented size="sm" :options="scopes" :model-value="current" :disabled="disabled" @update:model-value="scope.setScope(c, $event as Scope)" />
      <template v-if="current === 'some'">
        <div v-if="models.length" class="flex flex-wrap gap-1.5">
          <SChip v-for="m in models" :key="m" size="xs" :pressed="served.includes(m)" :disabled="disabled" :title="mapping?.[m] ? `${m} → ${mapping[m]}` : m" @update:pressed="toggle(m, $event)">{{ m }}</SChip>
        </div>
        <STagInput v-else :model-value="served" size="sm" :disabled="disabled" :placeholder="t('accounts.protocols.scope.addModel')" @update:model-value="scope.setModels(c, $event)" />
      </template>
    </div>
  </li>
</template>
