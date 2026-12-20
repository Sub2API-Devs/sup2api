<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import { useList } from '@sub2api/host'
import { SAlert, SBadge, SCard, SField, SHint, SPagination, SSelect, STable, type TableColumn } from '@sub2api/ui'
import KeyFilters from './KeyFilters.vue'
import { useCatalog } from './catalog'
import { describeEvent } from './describe'
import { applyQuery, emptyFilter, enumOptions, errorMessage, eventKinds, eventTone, filterQuery, keyListApi, modelCandidates, seesAllAccounts, useDwHost, weightOf, type Filter, type WeightEvent } from './host'

// Weight events (newest first): degrades, climbs, restores, revivals, cleared
// sticky sessions and resets, filtered by key and kind. A viewer of some
// accounts only (seesAllAccounts) picks an account first.
const props = defineProps<{ preset?: Filter | null }>()
const host = useDwHost()
const t = host.t
const catalog = useCatalog()

const filter = reactive(emptyFilter())
const kind = ref('')
const query = () => ({ ...filterQuery(filter), kind: kind.value })

const list = useList<WeightEvent>(keyListApi(), '/events', { ...emptyFilter(), kind: '' }, {
  pageSize: 50,
  immediate: !props.preset,
  url: { prefix: 'events_' }
})
function syncDraft() {
  filter.account_id = String(list.filters.account_id ?? '')
  filter.group_id = String(list.filters.group_id ?? '')
  filter.model = String(list.filters.model ?? '')
  kind.value = String(list.filters.kind ?? '')
}
syncDraft()
watch(() => [list.filters.account_id, list.filters.group_id, list.filters.model, list.filters.kind], syncDraft)
if (props.preset) {
  Object.assign(filter, filterQuery(props.preset))
  kind.value = ''
  Object.assign(list.filters, query())
}
const allAccounts = seesAllAccounts()
const needsAccount = computed(() => !allAccounts && !list.filters.account_id)
const error = computed(() => (list.error.value ? errorMessage(list.error.value, t('events.loadFailed')) : ''))
const models = computed(() => modelCandidates(list.items.value))

const search = () => applyQuery(list, query())

function clear() {
  Object.assign(filter, emptyFilter())
  kind.value = ''
  search()
}

watch(
  () => props.preset,
  (p) => {
    if (!p) return
    Object.assign(filter, filterQuery(p))
    kind.value = ''
    search()
  }
)

defineExpose({ reload: list.reload })

const kindOptions = computed(() => [{ value: '', label: t('events.allKinds') }, ...enumOptions('kind', eventKinds)])

const columns = computed<TableColumn[]>(() => [
  { key: 'created_at', label: t('events.col.time'), width: '10.5rem', nowrap: true },
  { key: 'kind', label: t('events.col.kind'), nowrap: true },
  { key: 'key', label: t('events.col.key'), ellipsis: '18rem' },
  { key: 'weight', label: t('events.col.weight'), nowrap: true },
  { key: 'rules', label: t('events.col.rules') },
  { key: 'detail', label: t('events.col.detail'), ellipsis: '18rem' }
])

/** Weight changes, and resets of a key that was off its base. */
const showsWeight = (e: WeightEvent) => e.kind.startsWith('weight_') || (e.kind === 'reset' && e.from !== e.to)
</script>

<template>
  <div>
    <SCard>
      <KeyFilters v-model="filter" :loading="list.loading.value" :models="models" @search="search" @clear="clear">
        <SField class="dw-filter" :label="t('events.kind')">
          <SSelect v-model="kind" :options="kindOptions" @update:model-value="search" />
        </SField>
      </KeyFilters>
    </SCard>

    <SAlert v-if="error" tone="danger" class="dw-section">{{ error }}</SAlert>
    <SAlert v-else-if="needsAccount" class="dw-section" data-testid="dw-needs-account">{{ t('filter.needsAccount') }}</SAlert>

    <SCard :padded="false" class="dw-section">
      <STable :columns="columns" :rows="list.items.value" :loading="list.loading.value" :empty-text="t('events.empty')" dense>
        <template #cell-created_at="{ row }">{{ host.i18n.formatDateTime(row.created_at) }}</template>
        <template #cell-kind="{ row }"><SBadge :tone="eventTone(row.kind)">{{ t(`kind.${row.kind}`) }}</SBadge></template>
        <template #cell-key="{ row }">
          <span>{{ catalog.accountName(row.account_id, row.account_name) }} · {{ row.group_id ? catalog.groupName(row.group_id) : t('filter.all') }}</span>
          <div class="dw-sub">{{ row.model || t('events.allModels') }}</div>
        </template>
        <template #cell-weight="{ row }">
          <span v-if="showsWeight(row)" class="dw-num">{{ weightOf(row.from) }} → {{ weightOf(row.to) }}</span>
          <SHint v-else inline>—</SHint>
        </template>
        <template #cell-rules="{ row }">
          <div class="dw-chips">
            <SBadge v-for="r in row.rules ?? []" :key="r" size="xs">{{ r }}</SBadge>
          </div>
        </template>
        <!-- The cell is cut at its width: the whole line is its title. -->
        <template #cell-detail="{ row }"
          ><span :title="describeEvent(row, t)">{{ describeEvent(row, t) }}</span></template
        >
      </STable>
      <div class="dw-pager">
        <SPagination v-model:page="list.page.value" v-model:page-size="list.pageSize.value" :total="list.total.value" />
      </div>
    </SCard>
  </div>
</template>
