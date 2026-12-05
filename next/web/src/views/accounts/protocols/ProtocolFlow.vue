<script setup lang="ts">
// One exit of the protocol card as a flow: the protocols clients call on the
// left, the exit's own passed straight through, the others converted by the
// common protocol in the middle, into the exit on the right, where its models
// are chosen. On a phone the same nodes run top to bottom without links: the
// entry passed through, the converted ones grouped, "↓ common protocol", the exit.
import { computed, ref, useId } from 'vue'
import { useI18n } from 'vue-i18n'
import { SIcon } from '@sub2api/ui'
import FlowEntry from './FlowEntry.vue'
import FlowExit from './FlowExit.vue'
import FlowLinks from './FlowLinks.vue'
import { FLOW_COLUMNS, FLOW_ROW, flowGeometry, type FlowLink } from './flowLayout'
import ModelScopePanel from './ModelScopePanel.vue'
import type { ProtocolColumn } from './protocolBinding'
import type { ProtocolScope } from './useProtocolScope'

const props = defineProps<{
  exit: ProtocolColumn
  scope: ProtocolScope
  models: readonly string[]
  mapping?: Record<string, string>
  disabled?: boolean
}>()
const { t } = useI18n()
const open = ref(false)
const panel = useId()

const converted = computed(() => props.scope.into(props.exit))
const at = computed(() => flowGeometry(converted.value.length))
const exitOn = computed(() => props.scope.isOn(props.exit))
/** The entries are rows of one height on a wide screen, across from their links. */
const rows = { gridAutoRows: `${FLOW_ROW}px` }

/** The links into the common protocol (the one passed through runs beside it), and those out of it into the exit. */
const links = computed(() => {
  const { direct, hub, exit, entry } = at.value
  const on = exitOn.value
  const entries = converted.value.map((c, i): FlowLink => ({ key: c.key, from: entry(i), to: hub, on: on && props.scope.isOn(c), dashed: !props.scope.isOn(c) }))
  const fromHub: FlowLink[] = entries.length ? [{ key: 'hub', from: hub, to: exit, on: on && converted.value.some(c => props.scope.isOn(c)) }] : []
  return { in: [{ key: 'direct', from: direct, to: direct, on }, ...entries], out: [{ key: 'direct', from: direct, to: exit, on }, ...fromHub] }
})
</script>

<template>
  <section class="rounded-xl border border-line p-3" :data-exit="exit.key" data-testid="protocol-flow">
    <div class="flex flex-col gap-2 sm:grid sm:gap-0" :style="{ gridTemplateColumns: FLOW_COLUMNS }">
      <ul class="flex flex-col gap-2 sm:grid sm:gap-0" :style="rows" data-testid="protocol-entries">
        <li class="flex items-center"><FlowEntry :column="exit" :on="exitOn" passthrough /></li>
        <li v-if="converted.length" class="max-sm:mt-1 max-sm:border-l-2 max-sm:border-line max-sm:pl-2 sm:contents">
          <ul class="flex flex-col gap-2 sm:contents">
            <li v-for="c in converted" :key="c.key" class="flex items-center">
              <FlowEntry :column="c" :on="scope.isOn(c)" :disabled="disabled || (!exitOn && !scope.isOn(c))" @tick="scope.tickEntry(c, $event)" />
            </li>
          </ul>
        </li>
      </ul>
      <FlowLinks :links="links.in" :height="at.height" />
      <div class="relative" :class="{ 'max-sm:hidden': !converted.length }">
        <div class="absolute inset-x-0 border-t-[1.5px] max-sm:hidden" :class="exitOn ? 'border-primary-500' : 'border-line'" :style="{ top: `${at.direct}px` }" />
        <p v-if="converted.length" class="flex items-center gap-1 pl-2 text-xs text-fg-subtle sm:absolute sm:inset-x-0 sm:-translate-y-1/2 sm:justify-center sm:rounded-full sm:bg-primary-50 sm:px-2 sm:py-1.5 sm:font-medium sm:text-primary-700 sm:dark:bg-primary-900/40 sm:dark:text-primary-300" :style="{ top: `${at.hub}px` }" data-testid="protocol-hub">
          <SIcon name="chevron-down" class="h-3.5 w-3.5 sm:hidden" />{{ t('accounts.protocols.card.flow.hub') }}
        </p>
      </div>
      <FlowLinks :links="links.out" :height="at.height" />
      <div class="sm:flex sm:items-center">
        <FlowExit v-model:open="open" class="w-full" :exit="exit" :scope="scope" :panel="panel" :disabled="disabled" />
      </div>
    </div>
    <ModelScopePanel v-if="exitOn && open" :id="panel" class="mt-3" :scope="scope.scopeOf(exit)" :served="scope.served(exit)" :models="models" :mapping="mapping" :disabled="disabled" :only-exit="scope.onlyExit(exit)" @scope="scope.setExit(exit, $event)" @models="scope.setExitModels(exit, $event)" />
  </section>
</template>
