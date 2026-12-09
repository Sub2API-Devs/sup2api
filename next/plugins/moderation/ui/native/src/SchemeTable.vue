<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import {
  SAlert,
  SBadge,
  SButton,
  SCard,
  SField,
  SFilterBar,
  SHint,
  SInput,
  SLink,
  SRowAction,
  SSegmented,
  SSelect,
  STable,
  STableColumnSettings,
  useTableColumns,
  useViewport,
  type TableColumn
} from '@sub2api/ui'
import BindingEditModal from './BindingEditModal.vue'
import { bindingKey, bindingKind, hasAccountBindings, resolveSteps, sortBindings, staleBinding } from './bindingOps'
import { useCatalog } from './catalog'
import { enumLabel, joinList } from './format'
import { defaultGroupCandidate, groupAccountsFirst, idNumber } from './forms'
import { canManage, deleteBinding, errorMessage, fetchAccountNames, putBinding, toastError, useModHost } from './host'
import type { Binding, BindingKind, BindingMode, SimMode } from './types'
import { useAsync } from './useAsync'

// The schemes (审核方案) of the schemes page: the bindings of flows to groups
// and accounts (CONTRACTS §72.17, §72.18), most specific first. A row is
// scope → flow → how it moderates (post / pre, with the sample rate of
// post) → the similarity block (off / shadow / enforce); manage users switch
// the last two in the row (PUT /bindings with the same flow, in effect at
// once) and change the rest in a dialog. A preview tells which
// binding a request of a group sent to an account goes by (both picked with
// the host's EntityPicker). The table names the bound accounts through the
// core's lookup, asked for those accounts only. Group bindings are the same
// ones the flows list edits. A binding to a disabled, unpublished or deleted
// flow does not apply (GET /bindings `inactive`, `fallback_reason`): its row
// is marked red with the flow its requests go by now (`effective_flow_id`),
// and the preview passes over it. Each table cell keeps to one line: the
// scope reads "account · in group".
const host = useModHost()
const t = host.t
const { EntityPicker } = host.components
const manage = computed(() => canManage())
const emit = defineEmits<{ (e: 'open-flow', id: number): void }>()
const { compact } = useViewport()

const catalog = useCatalog()
const rows = computed(() => sortBindings(catalog.state.bindings).map((b) => ({ ...b, key: bindingKey(b), stale: staleText(b) })))
/** The accounts the bindings name; their names are asked for again when a binding names another one. */
const boundAccounts = computed(() => [...new Set(rows.value.map((b) => b.account_id).filter((id) => id > 0))])
const accounts = useAsync(() => fetchAccountNames(boundAccounts.value), () => t('bindings.loadFailed'))
watch(() => boundAccounts.value.join(), accounts.reload, { immediate: true })
const reload = () => Promise.all([catalog.refresh(['bindings', 'flows', 'groups']), accounts.reload()])
defineExpose({ reload })

const error = computed(() => (catalog.state.errors.bindings ? errorMessage(catalog.state.errors.bindings, t('bindings.loadFailed')) : ''))
const inactive = computed(() => !catalog.state.accountBindingsActive && hasAccountBindings(rows.value))

const accountLabel = (id: number) => {
  const name = accounts.data.value?.get(id)
  return name ? `${name} #${id}` : `#${id}`
}
const groupLabel = (id: number) => (id === 0 ? t('flows.defaultGroup') : catalog.groupName(id))

// ---- filters
const kindFilter = ref<BindingKind | null>(null)
const query = ref('')
const kindOptions = computed(() => [
  { value: null, label: t('bindings.allKinds') },
  ...(['group_account', 'account', 'group'] as const).map((k) => ({ value: k, label: t(`bindings.kind.${k}`) }))
])
function resetFilters() {
  kindFilter.value = null
  query.value = ''
}
const filtered = computed(() => {
  const q = query.value.trim().toLowerCase()
  return rows.value.filter((b) => {
    if (kindFilter.value && bindingKind(b.group_id, b.account_id) !== kindFilter.value) return false
    if (!q) return true
    const text = [b.account_id ? accountLabel(b.account_id) : '', b.group_id || !b.account_id ? groupLabel(b.group_id) : '', flowText(b.flow_id)]
    return text.join(' ').toLowerCase().includes(q)
  })
})

const columns = computed<TableColumn[]>(() => {
  const c: TableColumn[] = [
    { key: 'scope', label: t('bindings.col.scope'), ellipsis: '24rem', hideable: false, mobile: 'title' },
    { key: 'kind', label: t('bindings.col.kind'), nowrap: true, mobile: 'status' },
    { key: 'flow', label: t('bindings.col.flow'), grow: true, mobile: 'meta', mobileSpan: 2 },
    { key: 'mode', label: t('schemes.col.mode'), nowrap: true, mobile: 'meta' },
    { key: 'sim', label: t('schemes.col.sim'), nowrap: true, mobile: 'meta' }
  ]
  if (manage.value) c.push({ key: 'actions', label: t('actions'), align: 'right', hideable: false })
  return c
})
const columnState = useTableColumns(columns, 'moderation-bindings')

const kindTone = (k: BindingKind) => (k === 'group_account' ? 'accent' : k === 'account' ? 'info' : 'gray')
/** What a binding leads to: its flow, or "not moderated" (flow 0). */
const flowText = (id: number) => (id ? catalog.flowName(id) : t('bindings.exempt'))
/** A binding that does not apply: why, and what its requests go by now. */
function staleText(b: Binding): { state: string; effective: string } | null {
  const s = staleBinding(b)
  if (!s) return null
  return {
    state: t('bindings.rowInactive', { reason: enumLabel('fallbackReason', s.reason) }),
    effective: s.effective === null ? t('bindings.effectivePerGroup') : t('bindings.effective', { target: flowText(s.effective) })
  }
}

const openFlow = (id: number) => emit('open-flow', id)

// ---- how a scheme moderates, switched in the row
const MODES: readonly BindingMode[] = ['post', 'pre']
const SIM_MODES: readonly SimMode[] = ['off', 'shadow', 'enforce']
const modeOptions = computed(() => MODES.map((m) => ({ value: m, label: t(`schemes.mode.${m}`) })))
const simOptions = computed(() => SIM_MODES.map((m) => ({ value: m, label: t(`schemes.sim.${m}`) })))
const modeTone = (m: BindingMode) => (m === 'pre' ? 'danger' : 'info')
const simTone = (m: SimMode) => (m === 'enforce' ? 'success' : m === 'shadow' ? 'purple' : 'gray')
const busyKey = ref('')
async function setRow(b: Binding, change: { mode?: BindingMode; sim_mode?: SimMode }) {
  if (change.mode === 'pre' && !(await host.confirm({ message: t('schemes.preConfirm'), confirmText: t('schemes.mode.pre') }))) return
  if (change.sim_mode === 'enforce' && !(await host.confirm({ message: t('schemes.enforceConfirm'), confirmText: t('schemes.sim.enforce') }))) return
  busyKey.value = bindingKey(b)
  try {
    await putBinding({ group_id: b.group_id, account_id: b.account_id, flow_id: b.flow_id, ...change })
    host.toast(t('bindings.saved'), 'success')
    await refreshBindings()
  } catch (e) {
    toastError(e)
  } finally {
    busyKey.value = ''
  }
}

// ---- edit
const editOpen = ref(false)
const editing = ref<Binding | null>(null)
function openEdit(b: Binding | null) {
  editing.value = b
  editOpen.value = true
}
const refreshBindings = () => catalog.refresh(['bindings', 'flows'])

async function remove(b: Binding) {
  const message = t('bindings.deleteConfirm', { scope: scopeText(b) })
  if (!(await host.confirm({ message, danger: true, confirmText: t('delete') }))) return
  try {
    await deleteBinding(b)
    host.toast(t('deleted'), 'success')
    await refreshBindings()
  } catch (e) {
    toastError(e)
  }
}

/** The second part of a scope: the group an account binding holds in, or whom a group binding covers. */
function scopeNote(b: Binding): string {
  if (b.account_id) return b.group_id ? t('bindings.inGroup', { group: groupLabel(b.group_id) }) : t('bindings.anyGroup')
  return b.group_id ? t('bindings.allAccounts') : t('bindings.defaultScope')
}
function scopeText(b: Binding): string {
  switch (bindingKind(b.group_id, b.account_id)) {
    case 'group':
      return groupLabel(b.group_id)
    case 'account':
      return t('bindings.accountAnyGroup', { account: accountLabel(b.account_id) })
    default:
      return t('bindings.accountInGroup', { account: accountLabel(b.account_id), group: groupLabel(b.group_id) })
  }
}

// ---- preview: which binding a request goes by
const preview = ref<{ group: string; account: string }>({ group: '', account: '' })
// The default group (0) stands for a group without a binding of its own.
const defaultGroup = computed(() => defaultGroupCandidate(t('flows.defaultGroup')))
const previewResult = computed(() => {
  const g = idNumber(preview.value.group)
  if (Number.isNaN(g)) return null
  const a = idNumber(preview.value.account) || 0
  const { hit, skipped } = resolveSteps(rows.value, g, a)
  const note = skipped.length ? t('bindings.previewSkipped', { scopes: joinList(skipped.map(scopeText)) }) : ''
  if (!hit) return { text: t('bindings.previewNone'), note, tone: 'gray' as const }
  return { text: t('bindings.previewBy', { scope: scopeText(hit), target: flowText(hit.flow_id) }), note, tone: hit.flow_id ? ('success' as const) : ('warning' as const) }
})
</script>

<template>
  <div>
    <SAlert v-if="inactive" tone="warning" class="mod-block">{{ t('bindings.inactive') }}</SAlert>
    <SHint size="xs" class="mod-block">{{ t('schemes.legend') }}</SHint>
    <SAlert v-if="error" tone="danger" class="mod-block">{{ error }}</SAlert>

    <SFilterBar :aria-label="t('filter')" :active-count="kindFilter ? 1 : 0" :dirty="!!kindFilter || query.trim() !== ''" :on-reset="resetFilters">
      <template #primary>
        <SInput v-model="query" type="search" size="sm" icon="search" :placeholder="t('bindings.search')" :aria-label="t('bindings.search')" class="mod-bindings-search" clearable />
      </template>
      <SSelect
        :model-value="kindFilter"
        :options="kindOptions"
        size="sm"
        class="mod-filter-sm"
        :aria-label="t('bindings.col.kind')"
        @update:model-value="kindFilter = $event as BindingKind | null"
      />
      <template #end>
        <STableColumnSettings :state="columnState" />
        <SButton v-if="manage && !compact" variant="primary" size="sm" icon="plus" @click="openEdit(null)">{{ t('bindings.add') }}</SButton>
      </template>
    </SFilterBar>
    <SButton v-if="manage && compact" fab icon="plus" :aria-label="t('bindings.add')" @click="openEdit(null)" />

    <SCard :padded="false" class="mod-section">
      <STable
        :columns="columnState.visibleColumns.value"
        :rows="filtered"
        :loading="catalog.state.loading"
        row-key="key"
        :empty-text="rows.length ? t('bindings.noMatch') : t('bindings.empty')"
        dense
      >
        <template #cell-scope="{ row, layout }">
          <!-- one line in the table; a phone card title may wrap -->
          <span :class="layout === 'card' ? 'mod-inline mod-wrap mod-gap' : 'mod-cell-line'" :title="scopeText(row)">
            <span class="mod-ellipsis">{{ row.account_id ? accountLabel(row.account_id) : groupLabel(row.group_id) }}</span>
            <span class="mod-sub">{{ scopeNote(row) }}</span>
          </span>
        </template>
        <template #cell-kind="{ row }">
          <SBadge :tone="kindTone(row.kind)">{{ t(`bindings.kind.${row.kind}`) }}</SBadge>
        </template>
        <template #cell-flow="{ row, layout }">
          <SBadge v-if="!row.flow_id" tone="warning">{{ t('bindings.exempt') }}</SBadge>
          <span v-else :class="layout === 'card' ? 'mod-inline mod-wrap mod-gap' : 'mod-cell-line'">
            <SLink as="button" class="mod-ellipsis" @click="openFlow(row.flow_id)">{{ flowText(row.flow_id) }}</SLink>
            <template v-if="row.stale">
              <SBadge tone="danger">{{ row.stale.state }}</SBadge>
              <span class="mod-text-danger" data-testid="mod-binding-effective">{{ row.stale.effective }}</span>
            </template>
          </span>
        </template>
        <template #cell-mode="{ row }">
          <span v-if="!row.flow_id" class="mod-sub">—</span>
          <span v-else class="mod-inline mod-gap">
            <SSegmented
              v-if="manage"
              :model-value="row.mode ?? 'post'"
              :options="modeOptions"
              size="sm"
              :disabled="busyKey === row.key"
              :aria-label="t('schemes.col.mode')"
              @update:model-value="setRow(row, { mode: $event as BindingMode })"
            />
            <SBadge v-else :tone="modeTone(row.mode ?? 'post')">{{ t(`schemes.mode.${row.mode ?? 'post'}`) }}</SBadge>
            <span v-if="(row.mode ?? 'post') === 'post'" class="mod-sub" data-testid="mod-scheme-sample">{{ t('schemes.sampleN', { n: row.sample_rate ?? 100 }) }}</span>
          </span>
        </template>
        <template #cell-sim="{ row }">
          <span v-if="!row.flow_id" class="mod-sub">—</span>
          <SSegmented
            v-else-if="manage"
            :model-value="row.sim_mode ?? 'off'"
            :options="simOptions"
            size="sm"
            :disabled="busyKey === row.key"
            :aria-label="t('schemes.col.sim')"
            @update:model-value="setRow(row, { sim_mode: $event as SimMode })"
          />
          <SBadge v-else :tone="simTone(row.sim_mode ?? 'off')">{{ t(`schemes.sim.${row.sim_mode ?? 'off'}`) }}</SBadge>
        </template>
        <template #cell-actions="{ row }">
          <span class="mod-row-actions">
            <SRowAction :label="t('edit')" @click="openEdit(row)" />
            <SRowAction :label="t('delete')" tone="danger" @click="remove(row)" />
          </span>
        </template>
      </STable>
    </SCard>

    <SCard :title="t('bindings.previewTitle')" class="mod-section">
      <div class="mod-bindings-preview">
        <SField :label="t('bindings.col.group')">
          <EntityPicker v-model:id="preview.group" kind="group" :extra="defaultGroup" />
        </SField>
        <SField :label="t('bindings.col.account')" :hint="t('bindings.previewNoAccount')">
          <EntityPicker v-model:id="preview.account" kind="account" :scope="groupAccountsFirst(preview.group)" />
        </SField>
      </div>
      <p v-if="previewResult" class="mod-bindings-result">
        <SBadge :tone="previewResult.tone" dot>{{ previewResult.text }}</SBadge>
        <span v-if="previewResult.note" class="mod-sub mod-ml">{{ previewResult.note }}</span>
      </p>
      <SHint v-else size="xs">{{ t('bindings.previewHint') }}</SHint>
    </SCard>

    <BindingEditModal v-model:open="editOpen" :binding="editing" @saved="refreshBindings" />
  </div>
</template>
