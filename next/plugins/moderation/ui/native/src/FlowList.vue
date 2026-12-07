<script setup lang="ts">
import { computed, ref } from 'vue'
import { isApiError } from '@sub2api/host'
import {
  SAlert,
  SBadge,
  SButton,
  SCard,
  SChipList,
  SDateTime,
  SDropdown,
  SFilterBar,
  SHint,
  SInput,
  SLink,
  SRowAction,
  SSwitch,
  STable,
  STableColumnSettings,
  STooltip,
  useTableColumns,
  useViewport,
  type MenuAction,
  type Tone,
  type TableColumn
} from '@sub2api/ui'
import EnabledBadge from './EnabledBadge.vue'
import FlowVersions from './FlowVersions.vue'
import { useCatalog } from './catalog'
import { legacyOf } from './flowOps'
import { enumLabel, joinList, ms, num, pct } from './format'
import { defaultGroupCandidate, idNumber } from './forms'
import { canManage, confirmDelete, deleteFlow, errorMessage, setFlowEnabled, toastError, useModHost } from './host'
import type { Flow, Spec } from './types'
import { exemptGroups, flowBindingsInactive, flowBound, groupCoverage } from './bindingOps'

// The flows of the schemes page (CONTRACTS §72.7, 0.16.0): one line a row
// (the groups bound as chips, the stages, 24 h stats, the version in effect
// and when it was saved, edit / versions / delete). A flow is part of a
// scheme; the schemes table binds it, the editor (open: the schemes page's
// ?flow=) changes it. Flows, auditors and groups come from the shared
// catalog; flow changes refresh the flows.
const host = useModHost()
const t = host.t
const { EntityPicker } = host.components
const manage = computed(() => canManage())
const emit = defineEmits<{ (e: 'open', id: number | null): void }>()
const { compact } = useViewport()

const catalog = useCatalog()
const rows = computed(() => catalog.state.flows)
const groups = computed(() => catalog.state.groups)
const loading = computed(() => catalog.state.loading)
const error = computed(() => (catalog.state.errors.flows ? errorMessage(catalog.state.errors.flows, t('flows.loadFailed')) : ''))
const refreshFlows = () => catalog.refresh(['flows', 'bindings'])

const groupLabel = (id: number) => (id === 0 ? t('flows.defaultGroup') : catalog.groupName(id))
const exempt = computed(() => exemptGroups(catalog.state.bindings))

const groupsOf = (f: Flow) => f.groups ?? []
const schemesOf = (f: Flow) => catalog.state.bindings.filter((b) => b.flow_id === f.id).length

function stagesSummary(s: Spec | null): string {
  if (!s?.stages?.length) return '—'
  return s.stages.map((st) => `${st.auditors.map(catalog.auditorName).join(' ∥ ')}${st.auditors.length > 1 ? ` (${enumLabel('combine', st.combine || 'any')}${st.combine === 'at_least' ? ' ' + st.n : ''})` : ''}`).join(' → ')
}
const groupChips = (f: Flow) => groupsOf(f).map((id) => ({ key: String(id), label: groupLabel(id), title: groupLabel(id) }))

// ---- filters
const nameQuery = ref('')
/** The group picker's id ('' = every group). */
const groupFilter = ref('')
const defaultGroup = computed(() => defaultGroupCandidate(t('flows.defaultGroup')))
const filtered = computed(() => {
  const q = nameQuery.value.trim().toLowerCase()
  const group = idNumber(groupFilter.value)
  return rows.value.filter((f) => (!groupFilter.value || groupsOf(f).includes(group)) && (!q || f.name.toLowerCase().includes(q)))
})
const filtersOn = computed(() => groupFilter.value !== '')
function resetFilters() {
  nameQuery.value = ''
  groupFilter.value = ''
}

const hasStats = computed(() => rows.value.some((f) => f.stats_24h))
const columns = computed<TableColumn[]>(() => {
  const c: TableColumn[] = [
    { key: 'name', label: t('flows.col.name'), nowrap: true, hideable: false, mobile: 'title' },
    { key: 'status', label: t('flows.col.status'), nowrap: true, mobile: 'status' },
    { key: 'groups', label: t('flows.col.groups'), nowrap: true, mobile: 'meta', mobileSpan: 2 },
    { key: 'stages', label: t('flows.col.stages'), grow: true, mobile: 'meta', mobileSpan: 2 }
  ]
  if (hasStats.value) {
    c.push(
      { key: 'audited', label: t('flows.col.audited'), align: 'right', nowrap: true, mobile: 'meta' },
      { key: 'rate', label: t('flows.col.suspiciousRate'), align: 'right', nowrap: true, mobile: 'meta' },
      { key: 'pre', label: t('flows.col.preAvg'), align: 'right', nowrap: true, defaultHidden: true, mobile: 'detail' }
    )
  }
  c.push(
    { key: 'saved_at', label: t('flows.col.saved'), nowrap: true, mobile: 'detail' },
    { key: 'actions', label: t('actions'), align: 'right', nowrap: true, hideable: false }
  )
  return c
})
const columnState = useTableColumns(columns, 'moderation-flows')

// group coverage under the table (new-api flows-table.tsx): short counts, the group names in a tooltip
const coverage = computed(() => {
  if (!groups.value.length) return null
  const c = groupCoverage(groups.value.map((g) => g.id), live.value, exempt.value)
  const names = (ids: number[]) => ({ groups: joinList(ids.map(groupLabel)) })
  const notes: Array<{ key: string; n: number; tone: Tone; tip: string }> = [
    { key: 'unbound', n: c.unbound.length, tone: 'warning', tip: t('flows.unboundGroups', names(c.unbound)) },
    { key: 'stale', n: c.stale.length, tone: 'danger', tip: t('flows.staleGroups', names(c.stale)) },
    { key: 'inactive', n: c.inactive.length, tone: 'gray', tip: t(c.defaultLive ? 'flows.disabledGroups' : 'flows.disabledGroupsOff', names(c.inactive)) },
    { key: 'exempt', n: c.exempt.length, tone: 'gray', tip: t('flows.exemptGroups', names(c.exempt)) }
  ]
  return { summary: t('flows.groupsSummary', { total: groups.value.length, bound: c.own.length }), notes: notes.filter((x) => x.n > 0) }
})

/** The flows as groupCoverage reads them (groups never null). */
const live = computed(() => rows.value.map((f) => ({ ...f, groups: groupsOf(f) })))

// ---- version history
const versionsOpen = ref(false)
const target = ref<Flow | null>(null)
function openVersions(f: Flow) {
  target.value = f
  versionsOpen.value = true
}

/** New of a manage user: in the filter bar's end on wide screens, under it on phones. */
const createActions = computed(() => {
  if (!manage.value) return []
  const noAuditor = !catalog.state.auditors.length
  return [
    { key: 'add', label: t('flows.add'), icon: 'plus', variant: 'primary' as const, disabled: noAuditor, title: noAuditor ? t('flows.needAuditor') : '', run: (): void => emit('open', null) }
  ]
})

/** The More menu of a row; a manage user's only (a viewer sees View and Versions as buttons). */
const menu = (f: Flow): MenuAction[] => [
  { key: 'versions', label: t('flows.versions'), icon: 'clock', hidden: !f.version },
  { key: 'delete', label: t('delete'), icon: 'trash', danger: true, divider: !!f.version }
]
function onMenu(f: Flow, key: string) {
  if (key === 'versions') openVersions(f)
  else if (key === 'delete') remove(f)
}

/** Groups moderated now that no flow would moderate once this one is disabled (its own groups fall back to the default group's flow when that is live). */
function lostGroups(f: Flow): number[] {
  const ids = groups.value.length ? [0, ...groups.value.map((g) => g.id)] : groupsOf(f)
  const before = new Set(groupCoverage(ids, live.value, exempt.value).moderated)
  const after = new Set(groupCoverage(ids, live.value.map((x) => (x.id === f.id ? { ...x, enabled: false } : x)), exempt.value).moderated)
  return [...before].filter((id) => !after.has(id))
}

async function toggle(f: Flow, on: boolean) {
  if (!on) {
    const lost = lostGroups(f)
    // its bindings stop applying: the groups and accounts fall back to wider bindings
    const message = [t('flows.disableConfirm', { name: f.name }), flowBound(f) ? t('flows.disableFallsBack') : '', lost.length ? t('flows.disableLoses', { groups: joinList(lost.map(groupLabel)) }) : ''].filter(Boolean).join(' ')
    if (!(await host.confirm({ message, danger: lost.length > 0, confirmText: t('flows.disable') }))) return
  }
  try {
    await setFlowEnabled(f.id, on)
    await refreshFlows()
  } catch (e) {
    toastError(e)
  }
}

function remove(f: Flow) {
  // an enabled flow with bindings cannot be deleted: say why instead of asking first
  if (f.enabled && flowBound(f)) {
    host.toast(t('flows.deleteBlocked'), 'warning')
    return
  }
  void confirmDelete(
    t('flows.deleteConfirm', { name: f.name }),
    () => deleteFlow(f.id),
    () => void refreshFlows(),
    (e) => (isApiError(e) && e.code === 'flow_in_use' ? t('flows.deleteBlocked') : errorMessage(e, t('actionFailed')))
  )
}

</script>

<template>
  <div>
    <div class="mod-section">
      <SHint class="mod-hint">{{ t('flows.hint') }}</SHint>
      <SFilterBar :aria-label="t('filter')" :active-count="filtersOn ? 1 : 0" :dirty="filtersOn || !!nameQuery" :on-reset="resetFilters" class="mod-block">
        <template #primary>
          <SInput v-model="nameQuery" type="search" size="sm" icon="search" :placeholder="t('flows.searchName')" :aria-label="t('flows.searchName')" class="mod-flows-search" clearable />
        </template>
        <EntityPicker v-model:id="groupFilter" kind="group" size="sm" :extra="defaultGroup" :placeholder="t('flows.groupFilter')" class="mod-flows-group" />
        <template #end>
          <STableColumnSettings :state="columnState" />
          <template v-if="!compact">
            <SButton v-for="a in createActions" :key="a.key" size="sm" :variant="a.variant" :icon="a.icon" :disabled="a.disabled" :title="a.title" @click="a.run">{{ a.label }}</SButton>
          </template>
        </template>
      </SFilterBar>
      <div v-if="compact && createActions.length" class="mod-toolbar">
        <SButton v-for="a in createActions" :key="a.key" :variant="a.variant" :icon="a.icon" :disabled="a.disabled" :title="a.title" @click="a.run">{{ a.label }}</SButton>
      </div>
      <SAlert v-if="error" tone="danger" class="mod-block">{{ error }}</SAlert>

      <SCard :padded="false">
        <STable :columns="columnState.visibleColumns.value" :rows="filtered" :loading="loading" :empty-text="rows.length ? t('flows.noMatch') : t('flows.empty')" dense>
          <template #cell-name="{ row }">
            <span class="mod-cell-line">
              <SLink as="button" class="mod-ellipsis" :title="row.name" @click="emit('open', row.id)">{{ row.name }}</SLink>
              <span class="mod-sub mod-num">#{{ row.id }}</span>
            </span>
          </template>
          <template #cell-status="{ row }">
            <span class="mod-cell-line" :title="flowBindingsInactive(row) ? t('flows.bindingsInactiveHint') : undefined">
              <SSwitch v-if="manage" :model-value="row.enabled" size="sm" :aria-label="t('enabled')" @update:model-value="toggle(row, $event)" />
              <EnabledBadge v-else :enabled="row.enabled" size="xs" />
              <SBadge v-if="!row.version" tone="warning" size="xs" :title="t('flows.notInEffectHint')">{{ t('flows.notInEffect') }}</SBadge>
              <SBadge v-else tone="info" size="xs">v{{ row.version }}</SBadge>
              <SBadge v-if="(row.legacy?.length ? row.legacy : legacyOf(row.spec)).length" tone="warning" size="xs" :title="t('flows.legacyHint')">{{ t('flows.legacyBadge') }}</SBadge>
            </span>
          </template>
          <template #cell-groups="{ row }">
            <span class="mod-cell-line">
              <SChipList v-if="groupsOf(row).length" :items="groupChips(row)" :max="2" />
              <SBadge v-else-if="!row.accounts?.length" tone="warning" size="xs">{{ t('flows.noGroups') }}</SBadge>
              <span v-if="row.accounts?.length" class="mod-sub" :title="t('flows.accountBindings', { n: row.accounts.length })">{{ t('flows.accountsN', { n: row.accounts.length }) }}</span>
              <span class="mod-sub">{{ t('flows.usedBySchemes', { n: schemesOf(row) }) }}</span>
            </span>
          </template>
          <template #cell-stages="{ row }"><span :title="stagesSummary(row.spec)">{{ stagesSummary(row.spec) }}</span></template>
          <template #cell-audited="{ row }"><span class="mod-num">{{ row.stats_24h ? num(row.stats_24h.audited) : '—' }}</span></template>
          <template #cell-rate="{ row }">
            <span class="mod-num">{{ row.stats_24h?.audited ? pct(row.stats_24h.suspicious_rate) : '—' }}</span>
          </template>
          <template #cell-pre="{ row }">
            <span class="mod-num">{{ row.stats_24h?.pre_avg_ms ? ms(Math.round(row.stats_24h.pre_avg_ms)) : '—' }}</span>
          </template>
          <template #cell-saved_at="{ row }"><SDateTime :value="row.saved_at" /></template>
          <template #cell-actions="{ row }">
            <span class="mod-cell-line">
              <SRowAction :label="manage ? t('edit') : t('flows.view')" @click="emit('open', row.id)" />
              <template v-if="manage">
                <SDropdown :actions="menu(row)" @select="onMenu(row, $event)" />
              </template>
              <SRowAction v-else-if="row.version" :label="t('flows.versions')" @click="openVersions(row)" />
            </span>
          </template>
        </STable>
      </SCard>

      <div v-if="coverage" class="mod-flows-coverage">
        <span>{{ coverage.summary }}</span>
        <STooltip v-for="c in coverage.notes" :key="c.key" :content="c.tip">
          <SBadge :tone="c.tone" size="xs">{{ t(`flows.coverage.${c.key}`, { n: c.n }) }}</SBadge>
        </STooltip>
        <span class="mod-sub">{{ t('flows.statsNote') }}</span>
      </div>

      <FlowVersions v-model:open="versionsOpen" :flow="target" @rolled-back="refreshFlows" />
    </div>
  </div>
</template>
