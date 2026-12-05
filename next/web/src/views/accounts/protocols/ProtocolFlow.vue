<script setup lang="ts">
// One exit of the protocol card as a flow: the protocols clients call on the
// left, passed straight through when it is the exit's own, else converted by
// the common protocol in the middle, into the exit on the right, where its
// models are chosen. On a narrow screen the flow runs top to bottom.
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { SButton, SCheckbox } from '@sub2api/ui'
import FlowEntry from './FlowEntry.vue'
import { FLOW_COLUMNS } from './flowLayout'
import ModelScopePanel from './ModelScopePanel.vue'
import type { ProtocolColumn } from './protocolBinding'
import { useProtocolLabels } from './protocolLabels'
import type { ProtocolScope } from './useProtocolScope'

const props = defineProps<{
  exit: ProtocolColumn
  scope: ProtocolScope
  models: string[]
  mapping?: Record<string, string>
  disabled?: boolean
}>()
const { t } = useI18n()
const labels = useProtocolLabels()
const open = ref(false)

const ROW = 44
const GAP = 40
const converted = computed(() => props.scope.into(props.exit))
const height = computed(() => Math.max(ROW * (1 + converted.value.length), 76))
const hubY = computed(() => ROW + (converted.value.length * ROW) / 2)
const exitY = computed(() => height.value / 2)
const exitScope = computed(() => props.scope.scopeOf(props.exit))
const exitOn = computed(() => exitScope.value !== 'off')
const isOn = (c: ProtocolColumn) => props.scope.scopeOf(c) !== 'off'
const summary = computed(() => (exitScope.value === 'some' ? t('accounts.protocols.scope.nModels', { n: props.scope.served(props.exit).length }) : t('accounts.protocols.scope.all')))
const curve = (y0: number, y1: number) => `M0 ${y0} C${GAP / 2} ${y0} ${GAP / 2} ${y1} ${GAP} ${y1}`
const line = (on: boolean) => (on ? 'text-primary-500' : 'text-line')
function tickExit(on: boolean) {
  props.scope.setExit(props.exit, on ? 'all' : 'off')
  if (!on) open.value = false
}
</script>

<template>
  <section class="rounded-xl border border-line p-3" :data-exit="exit.key" data-testid="protocol-flow">
    <div class="hidden sm:grid" :style="{ gridTemplateColumns: FLOW_COLUMNS, height: `${height}px` }">
      <ul>
        <li class="flex items-center" :style="{ height: `${ROW}px` }"><FlowEntry :column="exit" :on="exitOn" :disabled="disabled" @tick="tickExit" /></li>
        <li v-for="c in converted" :key="c.key" class="flex items-center" :style="{ height: `${ROW}px` }">
          <FlowEntry :column="c" :on="isOn(c)" :disabled="disabled || !exitOn" @tick="scope.tickEntry(c, $event)" />
        </li>
      </ul>
      <svg :viewBox="`0 0 ${GAP} ${height}`" preserveAspectRatio="none" width="100%" :height="height" fill="none" aria-hidden="true">
        <path :d="curve(ROW / 2, ROW / 2)" stroke="currentColor" stroke-width="1.5" vector-effect="non-scaling-stroke" :class="line(exitOn)" />
        <path v-for="(c, i) in converted" :key="c.key" :d="curve(ROW * (i + 1.5), hubY)" stroke="currentColor" stroke-width="1.5" vector-effect="non-scaling-stroke" :stroke-dasharray="isOn(c) ? undefined : '4 3'" :class="line(isOn(c) && exitOn)" />
      </svg>
      <div class="relative">
        <div class="absolute inset-x-0 border-t-[1.5px]" :class="exitOn ? 'border-primary-500' : 'border-line'" :style="{ top: `${ROW / 2}px` }" />
        <span class="absolute inset-x-0 -translate-y-full text-center text-xxs text-fg-subtle" :style="{ top: `${ROW / 2 - 2}px` }">{{ t('accounts.protocols.scope.flow.direct') }}</span>
        <div v-if="converted.length" class="absolute inset-x-0 -translate-y-1/2 rounded-full bg-primary-50 px-2 py-1.5 text-center text-xs font-medium text-primary-700 dark:bg-primary-900/40 dark:text-primary-300" :style="{ top: `${hubY}px` }" data-testid="protocol-hub">
          {{ t('accounts.protocols.scope.flow.hub') }}
        </div>
      </div>
      <svg :viewBox="`0 0 ${GAP} ${height}`" preserveAspectRatio="none" width="100%" :height="height" fill="none" aria-hidden="true">
        <path :d="curve(ROW / 2, exitY)" stroke="currentColor" stroke-width="1.5" vector-effect="non-scaling-stroke" :class="line(exitOn)" />
        <path v-if="converted.length" :d="curve(hubY, exitY)" stroke="currentColor" stroke-width="1.5" vector-effect="non-scaling-stroke" :class="line(exitOn && converted.some(isOn))" />
      </svg>
      <div class="relative">
        <div class="absolute inset-x-0 -translate-y-1/2" :style="{ top: `${exitY}px` }">
          <div class="rounded-xl border-2 px-3 py-2" :class="exitOn ? 'border-primary-500' : 'border-dashed border-line text-fg-muted'">
            <SCheckbox :model-value="exitOn" :disabled="disabled" :label="labels.columnName(exit)" class="font-semibold" @update:model-value="tickExit" />
            <div class="mt-1 flex items-center justify-between gap-2 pl-7 text-xs text-fg-subtle">
              <span>{{ t('accounts.protocols.scope.flow.exit') }}</span>
              <SButton v-if="exitOn" size="xs" :variant="exitScope === 'all' ? 'ghost' : 'secondary'" :disabled="disabled" data-testid="protocol-models" @click="open = !open">{{ summary }} ▾</SButton>
            </div>
          </div>
        </div>
      </div>
    </div>
    <div class="space-y-2 sm:hidden">
      <FlowEntry :column="exit" :on="exitOn" :disabled="disabled" @tick="tickExit" />
      <FlowEntry v-for="c in converted" :key="c.key" :column="c" :on="isOn(c)" :disabled="disabled || !exitOn" @tick="scope.tickEntry(c, $event)" />
      <p class="text-center text-xs text-fg-subtle">↓ {{ converted.length ? t('accounts.protocols.scope.flow.hub') : t('accounts.protocols.scope.flow.direct') }} ↓</p>
      <div class="flex items-center justify-between gap-2 rounded-xl border-2 px-3 py-2" :class="exitOn ? 'border-primary-500' : 'border-dashed border-line text-fg-muted'">
        <span class="min-w-0 truncate font-semibold">{{ t('accounts.protocols.scope.flow.exit') }} · {{ labels.columnName(exit) }}</span>
        <SButton v-if="exitOn" size="xs" class="shrink-0" :variant="exitScope === 'all' ? 'ghost' : 'secondary'" :disabled="disabled" data-testid="protocol-models" @click="open = !open">{{ summary }} ▾</SButton>
      </div>
    </div>
    <ModelScopePanel v-if="exitOn && open" class="mt-3" :scope="exitScope" :served="scope.served(exit)" :models="models" :mapping="mapping" :disabled="disabled" :only-exit="scope.onlyExit(exit)" @scope="scope.setExit(exit, $event)" @models="scope.setExitModels(exit, $event)" />
  </section>
</template>
