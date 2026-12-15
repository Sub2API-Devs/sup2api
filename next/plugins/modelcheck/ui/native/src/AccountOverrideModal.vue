<script setup lang="ts">
import { computed, reactive, watch } from 'vue'
import { SButton, SField, SHint, SModal, SRadioGroup, SSelect, type SelectOption } from '@sub2api/ui'
import ModelPicker from './ModelPicker.vue'
import { inspectable, useCatalog, useMcHost, type AccountOverride } from './host'

// Adds or edits an account override: the account (one serving a native
// chat protocol), then either its own models to verify or an exemption.
const props = defineProps<{ open: boolean; accountId: number; override: AccountOverride | null; taken: number[]; saving?: boolean }>()
const emit = defineEmits<{ (e: 'update:open', v: boolean): void; (e: 'save', id: number, o: AccountOverride): void }>()
const t = useMcHost().t
const catalog = useCatalog()

const draft = reactive({ account_id: 0, mode: 'custom' as AccountOverride['mode'], models: [] as string[], touched: false })

watch(
  () => props.open,
  open => {
    if (!open) return
    Object.assign(draft, { account_id: props.accountId, mode: props.override?.mode ?? 'custom', models: [...(props.override?.models ?? [])], touched: false })
  },
  { immediate: true }
)

const accountOptions = computed<SelectOption[]>(() =>
  catalog.state.accounts.filter(inspectable).map(a => ({
    value: a.id,
    label: a.name,
    hint: `#${a.id}`,
    description: a.native_protocols.join(t('sep')),
    disabled: props.taken.includes(a.id) && a.id !== props.accountId
  }))
)
const modeOptions = computed<SelectOption[]>(() => [
  { value: 'custom', label: t('mode.custom') },
  { value: 'exempt', label: t('mode.exempt') }
])
const candidates = computed(() => catalog.account(draft.account_id)?.inspectable_models ?? [])

const problem = computed(() => {
  if (!draft.account_id) return t('overrideModal.needAccount')
  if (draft.mode === 'custom' && !draft.models.length) return t('groupModal.needModels')
  return ''
})

function save() {
  draft.touched = true
  if (problem.value) return
  emit('save', draft.account_id, { mode: draft.mode, models: draft.mode === 'custom' ? [...draft.models] : [] })
}
</script>

<template>
  <SModal :open="open" :title="t(accountId ? 'overrideModal.titleEdit' : 'overrideModal.titleAdd')" width="lg" @update:open="emit('update:open', $event)">
    <div class="mc-form">
      <SField :label="t('overrideModal.account')" required>
        <SSelect v-model="draft.account_id" :options="accountOptions" searchable :disabled="!!accountId" :placeholder="t('overrideModal.accountPlaceholder')" />
      </SField>
      <SField :label="t('overrideModal.mode')">
        <SRadioGroup v-model="draft.mode" :options="modeOptions" inline />
      </SField>
      <SField v-if="draft.mode === 'custom' && draft.account_id" :label="t('groupModal.models')" required>
        <ModelPicker v-model="draft.models" :candidates="candidates" addable />
      </SField>
      <SHint v-else-if="draft.mode === 'exempt'" size="xs">{{ t('overrideModal.exemptHint') }}</SHint>
      <SHint v-if="draft.touched && problem" tone="danger">{{ problem }}</SHint>
    </div>
    <template #footer>
      <SButton @click="emit('update:open', false)">{{ t('cancel') }}</SButton>
      <SButton variant="primary" :loading="saving" data-testid="mc-override-save" @click="save">{{ t('overrideModal.save') }}</SButton>
    </template>
  </SModal>
</template>
