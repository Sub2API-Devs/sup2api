<script setup lang="ts">
// 开放的协议 of the merged protocol card (prototype): one list, the
// protocols the type binds natively first, then those a conversion serves.
// A ticked row is open for every model or for chosen ones; the model matrix
// below shows the open ones only.
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { SBadge, SCheckbox, SSegmented } from '@sub2api/ui'
import ConversionGradeBadge from '@/components/ConversionGradeBadge.vue'
import type { ProtocolColumn } from './protocolBinding'
import { useProtocolLabels } from './protocolLabels'
import ConversionNotes from './ConversionNotes.vue'
import type { Scope } from './protocolScope'
import type { ProtocolEditor } from './useProtocolEdit'
import type { ProtocolScope } from './useProtocolScope'

const props = defineProps<{ editor: ProtocolEditor; scope: ProtocolScope; disabled?: boolean }>()
const { t } = useI18n()
const labels = useProtocolLabels()
const { columns } = props.editor

const groups = computed(() => [
  { key: 'bind', hint: 'bindHint', rows: columns.value.own },
  { key: 'convert', hint: 'convertHint', rows: columns.value.cross }
].filter(g => g.rows.length))

const scopeOptions = (c: ProtocolColumn) => [
  { value: 'all', label: t('accounts.protocols.scope.all') },
  { value: 'some', label: props.scope.scopeOf(c) === 'some' ? t('accounts.protocols.scope.someN', { n: props.scope.served(c) }) : t('accounts.protocols.scope.some') }
]
const thirdParty = (c: ProtocolColumn) => !!(c.conversion?.inbound.third_party || c.conversion?.outbound.third_party)
</script>

<template>
  <div class="space-y-3" data-testid="protocol-scope-list">
    <section v-for="g in groups" :key="g.key" :data-group="g.key">
      <h4 class="mb-1 flex items-baseline gap-2 text-xs font-semibold text-fg">
        {{ t(`accounts.protocols.scope.${g.key}`) }}<span class="text-xxs font-normal text-fg-subtle">{{ t(`accounts.protocols.scope.${g.hint}`) }}</span>
      </h4>
      <ul class="divide-y divide-line rounded-xl border border-line">
        <li v-for="c in g.rows" :key="c.key" class="flex flex-wrap items-center gap-x-3 gap-y-1 px-3 py-2" :class="scope.scopeOf(c) === 'off' ? '' : 'bg-primary-50/40 dark:bg-primary-900/10'" :data-protocol="c.key">
          <SCheckbox :model-value="scope.scopeOf(c) !== 'off'" :disabled="disabled" :label="labels.columnName(c)" class="min-w-[10rem] font-medium" @update:model-value="scope.setScope(c, $event ? 'all' : 'off')" />
          <SBadge v-if="c.via === 'native'" tone="success" size="xs">{{ t('accounts.protocols.scope.native') }}</SBadge>
          <template v-else>
            <span class="text-xs text-fg-subtle">{{ t('accounts.protocols.extra.target', { target: labels.targetName(c) }) }}</span>
            <ConversionGradeBadge :grade="c.grade" size="xs" />
            <SBadge v-if="c.conversion?.suggested" tone="info" size="xs">{{ t('accounts.protocols.extra.suggested') }}</SBadge>
            <SBadge v-if="thirdParty(c)" tone="warning" size="xs">{{ t('accounts.protocols.extra.thirdParty') }}</SBadge>
          </template>
          <SSegmented
            v-if="scope.scopeOf(c) !== 'off'"
            size="sm"
            class="ms-auto"
            :options="scopeOptions(c)"
            :model-value="scope.scopeOf(c)"
            :disabled="disabled"
            :aria-label="labels.columnName(c)"
            data-testid="protocol-scope"
            @update:model-value="scope.setScope(c, $event as Scope)"
          />
          <ConversionNotes v-if="c.conversion" :conversion="c.conversion" class="basis-full ps-7" />
        </li>
      </ul>
    </section>
  </div>
</template>
