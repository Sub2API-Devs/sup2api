<script setup lang="ts">
// The changes of a protocol's inbound converter (design #25 §UB.2.3): who
// chose or switched it, and the core's automatic reverts with their reason.
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { api } from '@sub2api/host'
import { SBadge, SEmpty, SHint, STable, type TableColumn, type Tone } from '@sub2api/ui'
import type { ProtocolEvent, ProtocolEventAction } from '@/api/types'
import { useOptionalT } from '@/composables/optionalText'
import { latestOnly } from '@/composables/useLatestRequest'
import { notifyError } from '@/utils/errors'
import { formatDateTime } from '@/utils/format'
import { useProviderNames } from './providerNames'

const props = defineProps<{ protocol: string }>()
const { t } = useI18n()
const tr = useOptionalT()
const names = useProviderNames()

const items = ref<ProtocolEvent[]>([])
const loading = ref(false)
const failed = ref<unknown>(null)
const begin = latestOnly()

const columns = computed<TableColumn[]>(() => [
  { key: 'at', label: t('protocols.events.time'), nowrap: true, mobile: 'meta' },
  { key: 'action', label: t('protocols.events.action'), mobile: 'status' },
  { key: 'change', label: t('protocols.events.change'), mobile: 'title' },
  { key: 'actor', label: t('protocols.events.actor'), mobile: 'meta' }
])
const TONE: Record<ProtocolEventAction, Tone> = { choose: 'gray', switch: 'primary', revert: 'warning' }
/** A side nobody provided has no name. */
const provider = (id: string) => (id ? names.providerName(id) : t('protocols.events.none'))

async function load() {
  const fresh = begin()
  loading.value = true
  failed.value = null
  try {
    const res = await api.get<{ items: ProtocolEvent[] }>('/protocols/events', { protocol: props.protocol })
    if (fresh()) items.value = res.items ?? []
  } catch (e) {
    if (!fresh()) return
    failed.value = e
    notifyError(e)
  } finally {
    if (fresh()) loading.value = false
  }
}
watch(() => props.protocol, load, { immediate: true })
defineExpose({ reload: load })
</script>

<template>
  <STable :columns="columns" :rows="items" :loading="loading" :error="failed" row-key="id" data-testid="protocol-events">
    <template #empty><SEmpty size="sm" :text="t('protocols.events.empty')" /></template>
    <template #cell-at="{ row }">{{ formatDateTime(row.at) }}</template>
    <template #cell-action="{ row }">
      <SBadge :tone="TONE[row.action as ProtocolEventAction] ?? 'gray'" size="xs">{{ tr(`protocols.events.${row.action}`, undefined, row.action) }}</SBadge>
    </template>
    <template #cell-change="{ row }">{{ provider(row.from) }} → {{ provider(row.to) }}</template>
    <template #cell-actor="{ row }">
      <template v-if="row.actor">{{ row.actor }}</template>
      <template v-else>
        {{ t('protocols.events.system') }}
        <SHint v-if="row.reason" inline size="xs">· {{ tr(`protocols.events.reasons.${row.reason}`, undefined, row.reason) }}</SHint>
      </template>
    </template>
  </STable>
</template>
