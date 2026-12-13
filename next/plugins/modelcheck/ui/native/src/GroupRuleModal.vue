<script setup lang="ts">
import { computed, reactive, watch } from 'vue'
import { SButton, SCheckbox, SField, SHint, SModal, SRadioGroup, SSelect, type SelectOption } from '@sub2api/ui'
import ModelPicker from './ModelPicker.vue'
import { inspectable, modelsOf, useCatalog, useMcHost, type GroupRule, type Verifier } from './host'

// Adds or edits a group rule: the group, which of its accounts (all those
// serving a native chat protocol, or the ones ticked; the others are shown
// greyed out), the models to verify (the inspectable models of those
// accounts, plus ids typed by hand) and an optional verifier.
const props = defineProps<{ open: boolean; rule: GroupRule | null; taken: number[]; verifiers: Verifier[]; saving?: boolean }>()
const emit = defineEmits<{ (e: 'update:open', v: boolean): void; (e: 'save', rule: GroupRule): void }>()
const host = useMcHost()
const t = host.t
const catalog = useCatalog()

const draft = reactive<GroupRule>({ group_id: 0, scope: 'all', account_ids: [], models: [], verifier: '' })
const touched = reactive({ on: false })

watch(
  () => props.open,
  open => {
    if (!open) return
    Object.assign(draft, { group_id: 0, scope: 'all', account_ids: [], models: [], verifier: '' }, props.rule ? JSON.parse(JSON.stringify(props.rule)) : {})
    touched.on = false
  },
  { immediate: true }
)

const inGroup = (gid: number) => catalog.state.accounts.filter(a => a.group_ids.includes(gid))
const nativeCount = (gid: number) => inGroup(gid).filter(inspectable).length

const groupOptions = computed<SelectOption[]>(() =>
  catalog.state.groups.map(g => ({
    value: g.id,
    label: catalog.groupName(g.id),
    description: t('groupModal.nativeCount', { n: nativeCount(g.id) }),
    disabled: props.taken.includes(g.id) && g.id !== props.rule?.group_id
  }))
)

const accounts = computed(() => inGroup(draft.group_id))
const covered = computed(() => accounts.value.filter(a => inspectable(a) && (draft.scope === 'all' || draft.account_ids.includes(a.id))))
const candidates = computed(() => modelsOf(covered.value))

const scopeOptions = computed<SelectOption[]>(() => [
  { value: 'all', label: t('groupModal.scopeAll') },
  { value: 'accounts', label: t('groupModal.scopeAccounts') }
])
const verifierOptions = computed<SelectOption[]>(() => [
  { value: '', label: t('cfg.groups.defaultVerifier') },
  ...props.verifiers.map(v => ({ value: v.id, label: host.i18n.text(v.name) }))
])

function tick(id: number, on: boolean) {
  draft.account_ids = on ? [...new Set([...draft.account_ids, id])] : draft.account_ids.filter(x => x !== id)
}

const problem = computed(() => {
  if (!draft.group_id) return t('groupModal.needGroup')
  if (draft.scope === 'accounts' && !covered.value.length) return t('groupModal.needAccounts')
  if (!draft.models.length) return t('groupModal.needModels')
  return ''
})

function save() {
  touched.on = true
  if (problem.value) return
  const ids = new Set(accounts.value.filter(inspectable).map(a => a.id))
  emit('save', {
    group_id: draft.group_id,
    scope: draft.scope,
    account_ids: draft.scope === 'accounts' ? draft.account_ids.filter(id => ids.has(id)) : [],
    models: [...draft.models],
    ...(draft.verifier ? { verifier: draft.verifier } : {})
  })
}
</script>

<template>
  <SModal :open="open" :title="t(rule ? 'groupModal.titleEdit' : 'groupModal.titleAdd')" width="lg" @update:open="emit('update:open', $event)">
    <div class="mc-form">
      <SField :label="t('groupModal.group')" required>
        <SSelect v-model="draft.group_id" :options="groupOptions" searchable :disabled="!!rule" :placeholder="t('groupModal.groupPlaceholder')" />
      </SField>

      <SField v-if="draft.group_id" :label="t('groupModal.scope')">
        <SRadioGroup v-model="draft.scope" :options="scopeOptions" inline />
        <div v-if="draft.scope === 'accounts'" class="mc-account-list">
          <div v-for="a in accounts" :key="a.id" class="mc-account-row">
            <SCheckbox
              :model-value="draft.account_ids.includes(a.id)"
              :disabled="!a.native_protocols.length"
              :data-testid="`mc-acct-${a.id}`"
              @update:model-value="tick(a.id, $event)"
            >
              {{ a.name }} <span class="mc-id">#{{ a.id }}</span>
            </SCheckbox>
            <span v-if="a.native_protocols.length" class="mc-mono mc-muted">{{ a.native_protocols.join(t('sep')) }}</span>
            <SHint v-else inline size="xs">{{ t('groupModal.noNative') }}</SHint>
          </div>
          <SHint v-if="!accounts.length" size="xs">{{ t('groupModal.noAccounts') }}</SHint>
        </div>
        <SHint v-else size="xs">{{ t('groupModal.scopeAllHint', { n: covered.length }) }}</SHint>
      </SField>

      <SField v-if="draft.group_id" :label="t('groupModal.models')" :hint="t('groupModal.modelsHint')" required>
        <ModelPicker v-model="draft.models" :candidates="candidates" addable />
      </SField>

      <SField :label="t('groupModal.verifier')">
        <SSelect v-model="draft.verifier" :options="verifierOptions" />
      </SField>

      <SHint v-if="touched.on && problem" tone="danger">{{ problem }}</SHint>
    </div>
    <template #footer>
      <SButton @click="emit('update:open', false)">{{ t('cancel') }}</SButton>
      <SButton variant="primary" :loading="saving" data-testid="mc-group-save" @click="save">{{ t('groupModal.save') }}</SButton>
    </template>
  </SModal>
</template>
