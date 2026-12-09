<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { SBadge, SButton, SCard, SHint, SLink, STable, type TableColumn, type Tone } from '@sub2api/ui'
import type { ConverterState } from '@/api/types'
import { protocolPath, useConverterText } from '../converters'
import type { PluginDetail } from '../pluginUtil'

// The converters the plugin declares and whether each is in force (design
// #25 §UB.4.2). Read only: a side is switched on the protocols page, the one
// place that does it.
const props = defineProps<{ detail: PluginDetail }>()
const { t } = useI18n()
const { protocolName, sideName, reasonText, providerName, ownerName, stateText } = useConverterText()

const rows = computed(() => (props.detail.converters || []).map((c) => ({ ...c, _k: `${c.protocol}/${c.side}` })))
const columns = computed<TableColumn[]>(() => [
  { key: 'protocol', label: t('plugins.converters.columns.protocol'), mobile: 'title' },
  { key: 'side', label: t('plugins.converters.columns.side'), mobile: 'meta' },
  { key: 'state', label: t('plugins.converters.columns.state'), mobile: 'status' },
  { key: 'reason', label: t('plugins.converters.columns.reason'), mobile: 'meta', mobileSpan: 2 },
  { key: 'owner', label: t('plugins.converters.columns.owner'), mobile: 'meta' },
  { key: 'active', label: t('plugins.converters.columns.active'), mobile: 'meta' }
])
const TONES: Record<ConverterState, Tone> = { owner: 'success', replaced: 'info', inactive: 'warning' }
</script>

<template>
  <div class="space-y-3" data-testid="plugin-converters">
    <div class="flex flex-wrap items-center justify-between gap-2">
      <SHint>{{ t('plugins.converters.hint') }}</SHint>
      <SButton size="sm" to="/protocols" data-testid="converters-manage">{{ t('plugins.converters.manage') }}</SButton>
    </div>
    <SCard :padded="false">
      <STable :columns="columns" :rows="rows" row-key="_k">
        <template #cell-protocol="{ row }">
          <SLink :to="protocolPath(row.protocol)">{{ protocolName(row.protocol) }}</SLink>
          <SHint size="xs" class="font-mono">{{ row.protocol }}</SHint>
        </template>
        <template #cell-side="{ row }">{{ sideName(row) }}</template>
        <template #cell-state="{ row }">
          <SBadge :tone="TONES[row.state as ConverterState] ?? 'gray'" :data-state="row.state">{{ stateText(row) }}</SBadge>
        </template>
        <template #cell-reason="{ row }">{{ reasonText(row.reason) || '—' }}</template>
        <template #cell-owner="{ row }">{{ row.owner ? ownerName(row.owner) : '—' }}</template>
        <template #cell-active="{ row }">{{ row.active_provider ? providerName(row.active_provider) : t('plugins.converters.none') }}</template>
      </STable>
    </SCard>
  </div>
</template>
