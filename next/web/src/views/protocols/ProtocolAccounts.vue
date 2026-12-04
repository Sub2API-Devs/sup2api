<script setup lang="ts">
// The accounts opening a protocol through a conversion (design #25
// §UB.2.3): ticked on the account or opened by a model rule, a page at a
// time; "stale only" keeps those ticked while no conversion serves it.
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { api } from '@sub2api/host'
import { SBadge, SCheckbox, SEmpty, SHint, SLink, SPagination, STable, type TableColumn } from '@sub2api/ui'
import type { ProtocolAccount } from '@/api/types'
import { latestOnly } from '@/composables/useLatestRequest'
import { useAuthStore } from '@/stores/auth'
import { notifyError } from '@/utils/errors'
import { useAccountTypes } from '@/views/accounts/accountTypes'

const props = defineProps<{ protocol: string }>()
const { t } = useI18n()
const auth = useAuthStore()
const types = useAccountTypes()
void types.load()

const items = ref<ProtocolAccount[]>([])
const total = ref(0)
const page = ref(1)
const pageSize = ref(20)
const staleOnly = ref(false)
const loading = ref(false)
const failed = ref<unknown>(null)
const begin = latestOnly()

const columns = computed<TableColumn[]>(() => [
  { key: 'name', label: t('protocols.accountsTab.account'), mobile: 'title' },
  { key: 'type', label: t('protocols.accountsTab.type'), mobile: 'subtitle' },
  { key: 'source', label: t('protocols.accountsTab.source'), mobile: 'meta' }
])

/** The response is {items, total}, not the list envelope: the page is kept here. */
async function load() {
  const fresh = begin()
  loading.value = true
  failed.value = null
  try {
    const query = { side: 'inbound', page: page.value, page_size: pageSize.value, stale: staleOnly.value ? 'true' : undefined }
    const res = await api.get<{ items: ProtocolAccount[]; total: number }>(`/protocols/${encodeURIComponent(props.protocol)}/accounts`, query)
    if (!fresh()) return
    items.value = res.items ?? []
    total.value = res.total ?? items.value.length
  } catch (e) {
    if (!fresh()) return
    failed.value = e
    notifyError(e)
  } finally {
    if (fresh()) loading.value = false
  }
}
watch([page, pageSize], load)
// Another protocol or another filter starts at the first page.
watch([() => props.protocol, staleOnly], () => (page.value === 1 ? load() : (page.value = 1)), { immediate: true })
</script>

<template>
  <div class="flex flex-col gap-3" data-testid="protocol-accounts">
    <SCheckbox v-model="staleOnly" :label="t('protocols.accountsTab.staleOnly')" data-testid="protocol-accounts-stale" />
    <STable :columns="columns" :rows="items" :loading="loading" :error="failed" row-key="id">
      <template #empty><SEmpty size="sm" :text="t('protocols.accountsTab.empty')" /></template>
      <template #cell-name="{ row }">
        <span class="flex flex-wrap items-center gap-2">
          <SLink v-if="auth.has('account:update')" :to="{ path: '/accounts', query: { edit: String(row.id) } }">{{ row.name }}</SLink>
          <span v-else>{{ row.name }}</span>
          <SBadge v-if="row.stale" tone="warning" size="xs" data-testid="protocol-account-stale">{{ t('protocols.accountsTab.stale') }}</SBadge>
        </span>
      </template>
      <template #cell-type="{ row }">{{ types.label(row.plugin_key, row.type, row.type_label) }}</template>
      <template #cell-source="{ row }">
        {{ t(`protocols.accountsTab.sources.${row.source}`) }}
        <SHint v-if="row.models" inline size="xs">· {{ t('protocols.accountsTab.models', { n: row.models }) }}</SHint>
      </template>
      <template #footer>
        <SPagination v-model:page="page" v-model:page-size="pageSize" :total="total" />
      </template>
    </STable>
  </div>
</template>
