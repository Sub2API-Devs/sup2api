<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import { isApiError } from '@sub2api/host'
import { SAlert, SButton, SField, SHint, SInput, SModal, SSegmented, SSelect } from '@sub2api/ui'
import { bindingKind } from './bindingOps'
import { useCatalog } from './catalog'
import { defaultGroupCandidate, groupAccountsFirst, idNumber } from './forms'
import { fetchAccountGroups, putBinding, toastError, useModHost } from './host'
import type { Binding, BindingKind, BindingMode, SimMode } from './types'

// Adds or edits one scheme = binding (PUT /bindings, CONTRACTS §72.17,
// §72.18): what it covers (a group, an account within a group, an account
// in any group), the flow it runs, or "not moderated", how it moderates
// (post / pre), the similarity block and the sample rate of post. The group and the account are picked
// with the host's EntityPicker; an account that is not in the picked group
// gets a warning. An edit keeps what the binding covers and only changes the
// flow. Adding a binding that exists asks before it replaces the flow. Saving
// takes effect at once and creates no version. A binding to a disabled or
// unpublished flow does not apply (requests go by a wider binding): the form
// warns and points to "not moderated".
const props = defineProps<{ open: boolean; binding: Binding | null }>()
const emit = defineEmits<{ (e: 'update:open', v: boolean): void; (e: 'saved'): void }>()
const host = useModHost()
const t = host.t
const { EntityPicker } = host.components
const catalog = useCatalog()

const form = reactive({
  kind: 'group_account' as BindingKind,
  group: '' as string,
  account: '' as string,
  flow: 0 as number,
  mode: 'post' as BindingMode,
  sim_mode: 'off' as SimMode,
  sample_rate: 100 as number | string | null
})
const errs = reactive<{ group?: string; account?: string; sample_rate?: string }>({})
const modeOptions = computed(() => (['post', 'pre'] as const).map((m) => ({ value: m, label: t(`schemes.mode.${m}`) })))
const simOptions = computed(() => (['off', 'shadow', 'enforce'] as const).map((m) => ({ value: m, label: t(`schemes.sim.${m}`) })))
const saving = ref(false)

watch(
  () => props.open,
  (open) => {
    if (!open) return
    const b = props.binding
    Object.assign(
      form,
      b
        ? {
            kind: bindingKind(b.group_id, b.account_id),
            group: String(b.group_id),
            account: String(b.account_id),
            flow: b.flow_id,
            mode: b.mode ?? 'post',
            sim_mode: b.sim_mode ?? 'off',
            sample_rate: b.sample_rate ?? 100
          }
        : { kind: 'group_account', group: '', account: '', flow: catalog.state.flows.find((f) => f.enabled && f.version)?.id ?? 0, mode: 'post', sim_mode: 'off', sample_rate: 100 }
    )
    errs.group = errs.account = errs.sample_rate = undefined
  }
)

const kindOptions = computed(() => (['group_account', 'account', 'group'] as const).map((k) => ({ value: k, label: t(`bindings.kind.${k}`) })))
const needsGroup = computed(() => form.kind !== 'account')
const needsAccount = computed(() => form.kind !== 'group')

// Only a group binding takes the default group (0): the group picker's own
// candidate there, dropped when the kind changes.
const defaultGroup = computed(() => (form.kind === 'group' ? defaultGroupCandidate(t('flows.defaultGroup')) : []))
watch(
  () => form.kind,
  (kind) => {
    if (kind !== 'group' && form.group === '0') form.group = ''
  }
)
/** Within a group, its accounts are listed first (the others cannot serve its requests). */
const accountScope = computed(() => (form.kind === 'group_account' ? groupAccountsFirst(form.group) : undefined))

// The account picker lists every account, and an account outside the group
// gets none of its requests, so such a binding would never apply: the form
// warns once it knows the account's groups (never for a caller who may not
// read the account).
const accountGroups = ref<number[] | null>(null)
watch(
  () => (form.kind === 'group_account' ? idNumber(form.account) : NaN),
  async (account) => {
    accountGroups.value = null
    if (!(account > 0)) return
    const groups = await fetchAccountGroups(account)
    if (idNumber(form.account) === account) accountGroups.value = groups
  }
)
const outsideGroup = computed(() => {
  const group = idNumber(form.group)
  return form.kind === 'group_account' && group > 0 && !!accountGroups.value && !accountGroups.value.includes(group)
})

const flowOptions = computed(() => [
  { value: 0, label: t('bindings.exemptOption') },
  ...catalog.state.flows.map((f) => ({
    value: f.id,
    label: `${f.name} #${f.id}` + (!f.enabled ? ` · ${t('disabled')}` : !f.version ? ` · ${t('flows.notInEffect')}` : '')
  }))
])
const flowWarning = computed(() => {
  const f = catalog.flow(form.flow)
  return f && (!f.enabled || !f.version) ? t('bindings.inactiveFlowWarn') : ''
})

async function save() {
  errs.group = errs.account = errs.sample_rate = undefined
  const group = needsGroup.value ? idNumber(form.group) : 0
  const account = needsAccount.value ? idNumber(form.account) : 0
  if (Number.isNaN(group) || (form.kind === 'group_account' && group <= 0)) errs.group = t('bindings.groupRequired')
  if (Number.isNaN(account) || (needsAccount.value && account <= 0)) errs.account = t('bindings.accountRequired')
  const rate = Number(form.sample_rate)
  if (form.flow && form.mode === 'post' && !(Number.isInteger(rate) && rate >= 0 && rate <= 100)) errs.sample_rate = t('schemes.sampleInvalid')
  if (errs.group || errs.account || errs.sample_rate) return
  // how it moderates only matters with a flow ("not moderated" keeps what is stored)
  const body = {
    group_id: group,
    account_id: account,
    flow_id: form.flow,
    ...(form.flow ? { mode: form.mode, sim_mode: form.sim_mode, ...(form.mode === 'post' ? { sample_rate: rate } : {}) } : {})
  }
  saving.value = true
  try {
    try {
      await putBinding(body, !!props.binding)
    } catch (e) {
      if (!isApiError(e) || e.code !== 'binding_exists') throw e
      const now = Number(e.details.flow_id) || 0
      const message = t('bindings.replaceConfirm', { flow: now ? catalog.flowName(now) : t('bindings.exempt') })
      if (!(await host.confirm({ message, confirmText: t('bindings.replace') }))) return
      await putBinding(body, true)
    }
    host.toast(t('bindings.saved'), 'success')
    emit('update:open', false)
    emit('saved')
  } catch (e) {
    toastError(e)
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <SModal :open="open" :title="binding ? t('bindings.editTitle') : t('bindings.add')" width="md" @update:open="emit('update:open', $event)">
    <form class="mod-form" @submit.prevent="save">
      <SField :label="t('bindings.col.kind')" :hint="t(`bindings.kindHint.${form.kind}`)">
        <SSegmented v-model="form.kind" :options="kindOptions" :disabled="!!binding" block />
      </SField>
      <SField v-if="needsGroup" :label="t('bindings.col.group')" required :error="errs.group">
        <EntityPicker v-model:id="form.group" kind="group" :extra="defaultGroup" :disabled="!!binding" />
      </SField>
      <SField v-if="needsAccount" :label="t('bindings.col.account')" required :error="errs.account">
        <EntityPicker v-model:id="form.account" kind="account" :scope="accountScope" :disabled="!!binding" />
      </SField>
      <SAlert v-if="outsideGroup" tone="warning" dense>{{ t('bindings.accountOutsideGroup') }}</SAlert>
      <SField :label="t('bindings.col.flow')" :hint="t('bindings.flowHint')">
        <SSelect v-model="form.flow" :options="flowOptions" searchable />
      </SField>
      <SAlert v-if="flowWarning" tone="warning" dense>{{ flowWarning }}</SAlert>
      <template v-if="form.flow">
        <SField :label="t('schemes.col.mode')" :hint="t(`schemes.modeHint.${form.mode}`)">
          <SSegmented v-model="form.mode" :options="modeOptions" size="sm" />
        </SField>
        <SField v-if="form.mode === 'post'" :label="t('schemes.sampleRate')" :hint="t('schemes.sampleHint')" :error="errs.sample_rate">
          <SInput v-model="form.sample_rate" type="number" :min="0" :max="100" :step="1" suffix="%" class="mod-filter-sm" />
        </SField>
        <SField :label="t('schemes.col.sim')" :hint="t(`schemes.simHint.${form.sim_mode}`)">
          <SSegmented v-model="form.sim_mode" :options="simOptions" size="sm" />
        </SField>
      </template>
      <SHint size="xs">{{ t('bindings.priorityHint') }}</SHint>
    </form>
    <template #footer>
      <SButton @click="emit('update:open', false)">{{ host.i18n.t('ui.cancel') }}</SButton>
      <SButton variant="primary" :loading="saving" @click="save">{{ t('save') }}</SButton>
    </template>
  </SModal>
</template>
