<script setup lang="ts">
// Edits a user (PATCH /users/:id): name, status, owner, overdraft limit and
// the rate caps over all of its API keys.
import { computed, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { api } from '@sub2api/host'
import { SField, SFormModal, SInput, SSelect, toast } from '@sub2api/ui'
import type { User } from '@/api/types'
import EntityPicker from '@/components/EntityPicker.vue'
import { useStatusOptions } from '@/composables/crud'
import { P } from '@/generated/permissions'
import { useAuthStore } from '@/stores/auth'
import { notifyError } from '@/utils/errors'
import { applyFormError } from '@/utils/formErrors'
import UserLimitsFields from './UserLimitsFields.vue'
import { changedLimits, userLimitsErrors, userLimitsForm, type UserLimitsForm } from './userLimits'
import { OWNER_ERRORS } from './userOwner'

const open = defineModel<boolean>('open', { required: true })
const props = defineProps<{ user: User | null }>()
const emit = defineEmits<{ (e: 'saved'): void }>()
const { t } = useI18n()
const auth = useAuthStore()
const statusOptions = useStatusOptions()

const saving = ref(false)
const errors = ref<Record<string, string>>({})
const form = reactive({ display_name: '', status: 'active', owner_id: '', overdraft_limit: '' })
const limits = ref(userLimitsForm())
/** The caps read from the user detail; null until read, and then not sent: the list row may be older than the server. */
const loadedCaps = ref<UserLimitsForm | null>(null)
/** Numbers the openings of the dialog: an answer to an earlier one is dropped. */
let opening = 0
/** The overdraft limit read from the user detail (the list does not carry it); null until read, and then not sent. */
const readOverdraft = ref<string | null>(null)
// Naming the owner takes user:update over every user; a team holder's users stay under it.
const canSetOwner = computed(() => auth.has(P.UserUpdate))
// A non-negative decimal with at most 8 decimals (CONTRACTS §165).
const OVERDRAFT = /^\d+(\.\d{1,8})?$/

watch(open, (v) => {
  const u = props.user
  if (!v || !u) return
  Object.assign(form, { display_name: u.display_name, status: u.status, owner_id: u.owner_id ? String(u.owner_id) : '', overdraft_limit: '' })
  limits.value = userLimitsForm(u)
  readOverdraft.value = null
  loadedCaps.value = null
  errors.value = {}
  void loadDetail(u, ++opening)
})

/** Fills in what the list row lacks or has an older value of, and opens those fields. */
async function loadDetail(u: User, n: number) {
  try {
    const d = await api.get<User>(`/users/${u.id}`)
    if (!open.value || n !== opening) return
    form.overdraft_limit = readOverdraft.value = d?.overdraft_limit == null ? '' : String(d.overdraft_limit)
    if (!d) return
    loadedCaps.value = userLimitsForm(d)
    limits.value = userLimitsForm(d)
  } catch (e) {
    notifyError(e)
  }
}

/** The overdraft limit to send: undefined when unread or unchanged, null to follow the global default. */
function overdraftBody(): string | null | undefined {
  const v = form.overdraft_limit.trim()
  if (readOverdraft.value === null || v === readOverdraft.value) return undefined
  return v === '' ? null : v
}

async function submit() {
  const u = props.user
  if (!u) return
  const overdraft = overdraftBody()
  errors.value = userLimitsErrors(limits.value)
  if (overdraft && !OVERDRAFT.test(overdraft)) errors.value.overdraft_limit = t('users.overdraftInvalid')
  if (Object.keys(errors.value).length) return
  // Sent only when changed; 0 takes the owner away.
  const owner = Number(form.owner_id) || 0
  saving.value = true
  try {
    await api.patch(`/users/${u.id}`, {
      display_name: form.display_name.trim(),
      status: form.status,
      owner_id: canSetOwner.value && owner !== (u.owner_id ?? 0) ? owner : undefined,
      overdraft_limit: overdraft,
      ...changedLimits(limits.value, loadedCaps.value)
    })
    toast(t('common.updated'), 'success')
    open.value = false
    emit('saved')
  } catch (e) {
    applyFormError(e, errors, OWNER_ERRORS)
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <SFormModal v-model:open="open" :title="t('users.editTitle', { name: user?.email || '' })" :loading="saving" @submit="submit">
    <SField :label="t('users.displayName')" :error="errors.display_name">
      <SInput v-model="form.display_name" />
    </SField>
    <SField :label="t('common.status')" :error="errors.status">
      <SSelect v-model="form.status" :options="statusOptions" />
    </SField>
    <SField v-if="canSetOwner" :label="t('users.owner')" :hint="t('users.ownerHint')" :error="errors.owner_id">
      <EntityPicker v-model:id="form.owner_id" kind="user" :exclude="user ? [user.id] : []" data-testid="user-edit-owner" />
    </SField>
    <SField :label="t('users.overdraftLimit')" :hint="t('users.overdraftLimitHint')" :error="errors.overdraft_limit">
      <SInput
        v-model="form.overdraft_limit"
        mono
        inputmode="decimal"
        :suffix="t('common.usd')"
        :placeholder="t('users.overdraftFollowGlobal')"
        :disabled="readOverdraft === null"
        data-testid="user-edit-overdraft"
      />
    </SField>
    <UserLimitsFields v-model="limits" :errors="errors" :disabled="loadedCaps === null" />
  </SFormModal>
</template>
