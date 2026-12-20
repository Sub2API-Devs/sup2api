<script setup lang="ts">
import { computed, onMounted, ref, toRef, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRouter } from 'vue-router'
import { api, useUrlState } from '@sub2api/host'
import { SDateTime, SAlert, SCode, SHint, SPagination, STable, type TableColumn } from '@sub2api/ui'
import { errorMessage } from '@/utils/errors'

// Audit log rows (GET /audit-logs, audit:read) matching `query`, newest first.
// Writes served by plugin routes (plugin.route.write) show their request
// under the action. The page is in the URL (?<prefix>page=); a new `query`
// keeps it (Back / Forward restore both at once): a search moves to the first
// page through `firstPage()`.
const props = defineProps<{ query?: Record<string, string>; hideTarget?: boolean; prefix?: string }>()
const { t } = useI18n()
const router = useRouter()

interface AuditRow {
  id: number
  user_id: number | null
  user_email: string | null
  user_name: string | null
  action: string
  target_type: string
  target_id: string
  detail: Record<string, any> | null
  ip: string
  created_at: string
}

const rows = ref<AuditRow[]>([])
const pager = useUrlState({ page: 1, page_size: 20 }, { prefix: props.prefix, debounce: 0 })
const page = toRef(pager, 'page'), pageSize = toRef(pager, 'page_size'), total = ref(0), loading = ref(false), error = ref('')
let serial = 0
const columns = computed<TableColumn[]>(() => [
  { key: 'created_at', label: t('observe.time') },
  { key: 'user_id', label: t('observe.actor') },
  { key: 'action', label: t('observe.action') },
  ...(props.hideTarget ? [] : [{ key: 'target', label: t('observe.target') }]),
  { key: 'ip', label: t('common.ip') }
])

async function load() {
  const token = ++serial
  loading.value = true
  try {
    const r = await api.list<AuditRow>('/audit-logs', { ...props.query, page: page.value, page_size: pageSize.value })
    if (token !== serial) return
    rows.value = r.items
    total.value = r.page.total
    error.value = ''
    toLastPage()
  } catch (e) {
    if (token === serial) error.value = errorMessage(e)
  } finally {
    if (token === serial) loading.value = false
  }
}

/** A page past the end (a stale link, rows deleted) moves to the last page, replacing the entry. */
function toLastPage() {
  const last = Math.ceil(total.value / pageSize.value)
  if (rows.value.length || last < 1 || page.value <= last) return
  const key = (props.prefix ?? '') + 'page'
  const query = { ...router.currentRoute.value.query }
  // The URL owns the page: replace it there (a push would trap Back on the empty page).
  if (query[key] !== String(page.value)) return void (page.value = last)
  if (last > 1) query[key] = String(last)
  else delete query[key]
  void router.replace({ query })
}

/** Back to the first page, for a new search made here (its load follows the change). */
function firstPage() {
  page.value = 1
}

// One load for whatever changed together (a Back restoring the query and the page);
// a new page size starts from the first page.
watch([() => JSON.stringify(props.query || {}), page, pageSize], ([, p, size], [, , oldSize]) => {
  if (size !== oldSize && p !== 1) firstPage()
  else void load()
})
onMounted(load)
defineExpose({ load, loading, firstPage })
</script>

<template>
  <div>
    <SAlert v-if="error" tone="danger" class="mb-3">{{ error }}</SAlert>
    <STable card :columns="columns" :rows="rows" :loading="loading" row-key="id" expandable data-testid="audit-log-table">
      <template #cell-created_at="{ row }"><SDateTime mode="absolute" :value="row.created_at" /></template>
      <template #cell-user_id="{ row }">
        <template v-if="row.user_id == null">{{ t('observe.system') }}</template>
        <span v-else :title="row.user_email || undefined">{{ row.user_name || row.user_email || '#' + row.user_id }}</span>
      </template>
      <template #cell-action="{ row }">
        <span class="font-mono text-xs">{{ row.action }}</span>
        <SHint v-if="row.detail?.method" size="xs" class="font-mono">{{ row.detail.method }} {{ row.detail.path }} → {{ row.detail.status }}</SHint>
      </template>
      <template #cell-target="{ row }">{{ row.target_type }} · {{ row.target_id }}</template>
      <template #expand="{ row }"><SCode :text="JSON.stringify(row.detail, null, 2)" /></template>
      <template #footer>
        <SPagination v-model:page="page" v-model:page-size="pageSize" :total="total" />
      </template>
    </STable>
  </div>
</template>
