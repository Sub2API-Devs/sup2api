<script setup lang="ts">
import { computed, ref } from 'vue'
import { urlEnum, urlId, useDraftFilters } from '@sub2api/host'
import { SAlert, SBadge, SButton, SCard, SChip, SDateTime, SField, SInput, SPagination, SRowAction, SSelect, SStatCard, STable, useAutoRefresh, type SelectOption, type TableColumn } from '@sub2api/ui'
import ProbCell from './ProbCell.vue'
import {
  canManage,
  emptyResultFilters,
  emptyStats,
  enumOptions,
  errorMessage,
  modelsOf,
  partialVerdict,
  PROBES,
  resultKey,
  states,
  stateTone,
  unixDate,
  useCatalog,
  useMcHost,
  useResultList,
  useRun,
  type Result,
  type RunBody,
  type Stats
} from './host'

// Every verified (account, model): five counters (clicking one filters by
// its state), the filters, a run of what is filtered, and the result table
// with the highest-probability model, its Top-3 candidates and a per-row
// rerun. The filters and page live in the URL; the selects apply at once,
// the search box when submitted. `accountId` (the page's ?account=) presets
// the account filter.
const props = defineProps<{ accountId?: number }>()
const host = useMcHost()
const t = host.t
const manage = computed(() => canManage())
const catalog = useCatalog()

const stats = ref<Stats>(emptyStats())
const list = useResultList(emptyResultFilters(), s => (stats.value = s), {
  pageSize: 50,
  immediate: false,
  url: { debounce: 0, parse: raw => ({ group_id: urlId(raw.group_id), account_id: urlId(raw.account_id), state: urlEnum(raw.state, states) }) }
})
const filter = list.filters
const { draft, apply } = useDraftFilters(filter, { fromDraft: d => ({ ...d, q: d.q.trim() }) })
const preset = props.accountId ? String(props.accountId) : ''
// A new preset loads through the filter change, anything else loads here.
if (preset && filter.account_id !== preset) filter.account_id = preset
else void list.reload()

const error = computed(() => (list.error.value ? errorMessage(list.error.value, t('status.loadFailed')) : ''))
const load = list.reload
// While checks run, their rows refresh by themselves.
useAutoRefresh(load, () => (stats.value.running > 0 ? 10_000 : 0))

/** Applies the draft (back to page 1), or reloads when it is the applied filter. */
function search() {
  if (!apply()) void load()
}

function setState(s: string) {
  draft.state = filter.state === s ? '' : s
  search()
}

function clearAccount() {
  draft.account_id = ''
  search()
}

defineExpose({ reload: () => Promise.all([load(), catalog.reload()]) })

const groupOptions = computed<SelectOption[]>(() => [{ value: '', label: t('filter.all') }, ...catalog.state.groups.map(g => ({ value: String(g.id), label: catalog.groupName(g.id) }))])
const modelOptions = computed<SelectOption[]>(() => [{ value: '', label: t('filter.all') }, ...modelsOf(catalog.state.accounts).map(m => ({ value: m, label: m }))])
const stateOptions = computed<SelectOption[]>(() => [{ value: '', label: t('filter.all') }, ...enumOptions('state', states)])

const cards = computed(() => [
  { key: '', label: t('stats.total'), value: stats.value.total, tone: 'primary' as const, icon: 'list' },
  { key: 'matched', label: t('stats.matched'), value: stats.value.matched, tone: 'success' as const, icon: 'check' },
  { key: 'mismatched', label: t('stats.mismatched'), value: stats.value.mismatched, tone: 'danger' as const, icon: 'x' },
  { key: 'low_confidence', label: t('stats.low_confidence'), value: stats.value.low_confidence, tone: 'accent' as const, icon: 'info' },
  { key: 'insufficient', label: t('stats.insufficient'), value: stats.value.insufficient, tone: 'info' as const, icon: 'info' },
  { key: 'pending', label: t('stats.pending'), value: stats.value.pending, tone: 'warning' as const, icon: 'clock' }
])

const columns = computed<TableColumn[]>(() => [
  { key: 'account', label: t('status.col.account'), nowrap: true, mobile: 'title' },
  { key: 'native_protocol', label: t('status.col.protocol'), nowrap: true, mobile: 'meta' },
  { key: 'source', label: t('status.col.source'), mobile: 'meta' },
  { key: 'model', label: t('status.col.model'), nowrap: true, mobile: 'subtitle' },
  { key: 'state', label: t('status.col.state'), nowrap: true, mobile: 'status' },
  { key: 'top', label: t('status.col.top'), mobile: 'detail', mobileSpan: 2 },
  { key: 'checked_at', label: t('status.col.checked'), nowrap: true, mobile: 'meta' },
  ...(manage.value ? [{ key: 'actions', label: '', align: 'right' as const, nowrap: true }] : [])
])

const sourceText = (r: Result) =>
  r.source === 'account' ? t('source.account') : t('source.group', { name: r.source_group_ids.map(id => catalog.state.groups.find(g => g.id === id)?.name ?? `#${id}`).join(t('sep')) })

const { busy, run } = useRun(load)

const runRow = (r: Result) => run({ account_ids: [r.account_id], models: [r.model] }, resultKey(r))

// What the applied filter covers as a run: the account (by id, or the
// catalog accounts whose name or id holds the search), group, model, state.
function filteredRun(): RunBody {
  const body: RunBody = {}
  const q = filter.q.trim().toLowerCase()
  if (filter.account_id) body.account_ids = [Number(filter.account_id)]
  else if (q) body.account_ids = catalog.state.accounts.filter(a => a.name.toLowerCase().includes(q) || String(a.id) === q).map(a => a.id)
  if (filter.group_id) body.group_id = Number(filter.group_id)
  if (filter.model) body.models = [filter.model]
  if (filter.state) body.state = filter.state
  return body
}

async function runFiltered() {
  const body = filteredRun()
  if (body.account_ids && !body.account_ids.length) {
    host.toast(t('run.noAccounts'), 'warning')
    return
  }
  if (!(await host.confirm({ message: t('run.filteredConfirm', { n: list.total.value }), confirmText: t('run.now') }))) return
  await run(body, 'filtered')
}
</script>

<template>
  <div>
    <div class="mc-stats">
      <SStatCard
        v-for="c in cards"
        :key="c.key || 'total'"
        :label="c.label"
        :value="c.value"
        :tone="c.tone"
        :icon="c.icon"
        compact
        selectable
        :selected="filter.state === c.key && (c.key !== '' || !filter.state)"
        :data-testid="`mc-stat-${c.key || 'total'}`"
        @click="setState(c.key)"
      />
    </div>

    <SCard class="mc-section">
      <div class="mc-filters">
        <SField class="mc-filter" :label="t('filter.group')">
          <SSelect v-model="draft.group_id" :options="groupOptions" searchable @update:model-value="search" />
        </SField>
        <SField class="mc-filter mc-filter-wide" :label="t('filter.account')">
          <SInput v-model="draft.q" icon="search" clearable :placeholder="t('filter.accountPlaceholder')" @keydown.enter="search" @clear="search" />
        </SField>
        <SField class="mc-filter" :label="t('filter.model')">
          <SSelect v-model="draft.model" :options="modelOptions" searchable creatable @update:model-value="search" @create="(m: string) => ((draft.model = m), search())" />
        </SField>
        <SField class="mc-filter" :label="t('filter.state')">
          <SSelect v-model="draft.state" :options="stateOptions" @update:model-value="search" />
        </SField>
        <div class="mc-filter-actions">
          <SButton icon="search" :loading="list.loading.value" @click="search">{{ t('filter.search') }}</SButton>
          <SButton v-if="manage" variant="primary" icon="play" :loading="busy === 'filtered'" :disabled="!list.total.value" data-testid="mc-run-filtered" @click="runFiltered">
            {{ t('run.filtered') }}
          </SButton>
        </div>
      </div>
      <div v-if="filter.account_id" class="mc-chips mc-filter-chips">
        <SChip closable tone="info" :close-label="t('filter.clear')" @close="clearAccount">{{ t('filter.accountChip', { name: catalog.accountName(Number(filter.account_id)) }) }}</SChip>
      </div>
    </SCard>

    <SAlert v-if="error" tone="danger" class="mc-section">{{ error }}</SAlert>

    <SCard class="mc-section" :padded="false">
      <STable :columns="columns" :rows="list.items.value" row-key="key" :loading="list.loading.value" dense :empty-text="t('status.empty')">
        <template #cell-account="{ row }">
          <span>{{ row.account_name || catalog.accountName(row.account_id) }}</span>
          <span class="mc-id">#{{ row.account_id }}</span>
        </template>
        <template #cell-native_protocol="{ row }">
          <SBadge v-if="row.native_protocol" size="xs" tone="gray" class="mc-mono">{{ row.native_protocol }}</SBadge>
          <span v-else class="mc-muted">—</span>
        </template>
        <template #cell-source="{ row }">{{ sourceText(row) }}</template>
        <template #cell-model="{ row }"><span class="mc-mono">{{ row.model }}</span></template>
        <template #cell-state="{ row }">
          <SBadge :tone="stateTone(row.state)" size="xs" dot>{{ t(`state.${row.state}`) }}</SBadge>
          <SBadge
            v-if="partialVerdict(row)"
            tone="warning"
            size="xs"
            class="mc-ml-xs"
            :title="t('status.partialHint', { n: row.valid_samples ?? 0, total: PROBES })"
            data-testid="mc-partial-badge"
          >
            {{ t('status.partialBadge', { n: row.valid_samples ?? 0, total: PROBES }) }}
          </SBadge>
        </template>
        <template #cell-top="{ row }"><ProbCell :row="row" /></template>
        <template #cell-checked_at="{ row }">
          <SDateTime :value="unixDate(row.checked_at)" mode="relative" :empty="t('status.never')" />
        </template>
        <template #cell-actions="{ row }">
          <SRowAction
            :label="t(row.checked_at ? 'run.retest' : 'run.now')"
            :loading="busy === resultKey(row)"
            :disabled="row.state === 'running'"
            @click="runRow(row)"
          />
        </template>
      </STable>
      <div v-if="list.total.value > list.pageSize.value" class="mc-pager">
        <SPagination v-model:page="list.page.value" v-model:page-size="list.pageSize.value" :total="list.total.value" />
      </div>
    </SCard>
  </div>
</template>
