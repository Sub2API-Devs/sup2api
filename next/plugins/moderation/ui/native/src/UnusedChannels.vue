<script setup lang="ts">
import { computed, ref } from 'vue'
import { isApiError } from '@sub2api/host'
import { SCard, SDisclosure, SRowAction, STable, type TableColumn } from '@sub2api/ui'
import ChannelEditModal from './ChannelEditModal.vue'
import { useCatalog } from './catalog'
import { enumLabel, joinList } from './format'
import { canManage, confirmDelete, deleteChannel, errorDetails, errorMessage, useModHost } from './host'
import type { Channel } from './types'

// The connections (channels, 0.16.0: edited in the auditor form) that no
// auditor uses, folded under the auditors: to view, edit or delete. The
// channels stay a table of their own in the plugin; only their page went.
const host = useModHost()
const t = host.t
const manage = computed(() => canManage())
const catalog = useCatalog()

/** A channel no auditor names (used_by from GET /channels, else the auditor list). */
const rows = computed(() => {
  const used = new Set(catalog.state.auditors.map((a) => a.channel_id))
  return catalog.state.channels.filter((c) => !(c.used_by?.length || used.has(c.id)))
})

const columns = computed<TableColumn[]>(() => [
  { key: 'name', label: t('channels.col.name'), nowrap: true, mobile: 'title' },
  { key: 'type', label: t('channels.col.type'), nowrap: true, mobile: 'meta' },
  { key: 'base_url', label: t('channels.col.baseUrl'), grow: true, mobile: 'subtitle' },
  { key: 'actions', label: t('actions'), align: 'right', nowrap: true }
])

const editOpen = ref(false)
const editing = ref<Channel | null>(null)
function openEdit(c: Channel) {
  editing.value = c
  editOpen.value = true
}

/** Why a channel cannot be deleted: the auditors using it. */
function deleteError(e: unknown): string {
  if (!isApiError(e) || e.status !== 409) return errorMessage(e, t('actionFailed'))
  const names = errorDetails(e, 'auditors').map((a) => a.name || `#${a.id}`)
  return names.length ? t('channels.inUse', { names: joinList(names) }) : errorMessage(e, t('actionFailed'))
}
const remove = (c: Channel) =>
  confirmDelete(t('channels.deleteConfirm', { name: c.name }), () => deleteChannel(c.id), () => void catalog.refresh(['channels']), deleteError)
</script>

<template>
  <div>
    <SCard v-if="rows.length" data-testid="mod-unused-channels">
      <SDisclosure variant="section" :label="t('auditors.unusedChannels', { n: rows.length })" :description="t('auditors.unusedChannelsHint')">
        <STable :columns="columns" :rows="rows" dense>
          <template #cell-name="{ row }">{{ row.name }} <span class="mod-sub mod-num">#{{ row.id }}</span></template>
          <template #cell-type="{ row }">{{ enumLabel('channelType', row.type) }}<template v-if="row.type === 'llm' && row.protocol"> · {{ enumLabel('protocol', row.protocol) }}</template></template>
          <template #cell-base_url="{ row }"><code class="mod-code mod-code-plain">{{ row.base_url }}</code></template>
          <template #cell-actions="{ row }">
            <span class="mod-cell-line">
              <SRowAction :label="manage ? t('edit') : t('view')" @click="openEdit(row)" />
              <SRowAction v-if="manage" :label="t('delete')" tone="danger" @click="remove(row)" />
            </span>
          </template>
        </STable>
      </SDisclosure>
    </SCard>
    <ChannelEditModal v-model:open="editOpen" :channel="editing" :readonly="!manage" @saved="catalog.refresh(['channels', 'auditors'])" />
  </div>
</template>
