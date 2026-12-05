<script setup lang="ts">
// One native protocol of the protocol card (prototype): passed through to
// the upstream, for all models unless chosen ones; under it the protocols
// converted into it, each for all models or chosen ones, and a menu to add
// another source.
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { SBadge, SDropdown, SLink, type MenuAction } from '@sub2api/ui'
import ConversionGradeBadge from '@/components/ConversionGradeBadge.vue'
import type { ProtocolColumn } from './protocolBinding'
import { useProtocolLabels } from './protocolLabels'
import ConversionNotes from './ConversionNotes.vue'
import ScopeRow from './ScopeRow.vue'
import type { ProtocolScope } from './useProtocolScope'

const props = defineProps<{ column: ProtocolColumn; scope: ProtocolScope; models: string[]; mapping?: Record<string, string>; disabled?: boolean }>()
const { t } = useI18n()
const labels = useProtocolLabels()

const sources = computed(() => props.scope.sourcesOf(props.column))
const open = computed(() => sources.value.filter(c => props.scope.scopeOf(c) !== 'off'))
const addable = computed<MenuAction[]>(() =>
  sources.value.filter(c => props.scope.scopeOf(c) === 'off').map(c => ({ key: c.key, label: `${labels.columnName(c)} · ${t(`accounts.conversion.grades.${c.grade}`)}${c.conversion?.suggested ? ` · ${t('accounts.protocols.extra.suggested')}` : ''}` }))
)
const suggested = computed(() => sources.value.filter(c => c.conversion?.suggested && props.scope.scopeOf(c) === 'off'))
const closed = computed(() => props.scope.scopeOf(props.column) === 'off')
const add = (key: string) => props.scope.setScope(sources.value.find(c => c.key === key)!, 'all')
const thirdParty = (c: ProtocolColumn) => !!(c.conversion?.inbound.third_party || c.conversion?.outbound.third_party)
</script>

<template>
  <li class="px-4 py-3" :data-native="column.key">
    <ScopeRow :column="column" :scope="scope" :models="models" :mapping="mapping" :disabled="disabled">
      <span class="text-sm font-semibold" :class="closed ? 'text-fg-subtle line-through' : 'text-fg'">{{ labels.columnName(column) }}</span>
      <span class="text-xs text-fg-subtle">{{ t('accounts.protocols.scope.passthrough') }}</span>
    </ScopeRow>
    <ul v-if="open.length" class="mt-2 space-y-2 border-s-2 border-line ps-4">
      <li v-for="c in open" :key="c.key">
        <ScopeRow :column="c" :scope="scope" :models="models" :mapping="mapping" :disabled="disabled">
          <span class="text-fg-subtle">←</span>
          <span class="text-sm text-fg">{{ labels.columnName(c) }}</span>
          <ConversionGradeBadge :grade="c.grade" size="xs" />
          <SBadge v-if="thirdParty(c)" tone="warning" size="xs">{{ t('accounts.protocols.extra.thirdParty') }}</SBadge>
          <template #notes><ConversionNotes v-if="c.conversion" :conversion="c.conversion" class="mt-0.5" /></template>
        </ScopeRow>
      </li>
    </ul>
    <div v-if="addable.length" class="mt-1 flex flex-wrap items-center gap-x-3 ps-3">
      <SDropdown :actions="addable" :label="t('accounts.protocols.scope.addSource')" align="start" width="22rem" :disabled="disabled" @select="add" />
      <span v-if="suggested.length" class="text-xs text-fg-subtle" data-testid="protocol-suggestion">
        {{ t('accounts.protocols.scope.suggest', { names: suggested.map(c => labels.protocolName(c.key)).join('、') }) }}
        <SLink as="button" class="ms-1" :disabled="disabled" @click="suggested.forEach(c => scope.setScope(c, 'all'))">{{ t('accounts.protocols.scope.enable') }}</SLink>
      </span>
    </div>
  </li>
</template>
