<script setup lang="ts">
// Assigns the roles of a user (PUT /users/:id/roles).
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { api } from '@sub2api/host'
import { SBadge, SChoiceCards, SFormModal, SHint, toast, type ChoiceOption } from '@sub2api/ui'
import type { Role, User } from '@/api/types'
import { DEFAULT_ROLE, SUPPLIER_ROLE, useAssignableRoles, withSupplierUser } from '@/composables/useAssignableRoles'
import { lt } from '@/i18n'
import { notifyError } from '@/utils/errors'

const open = defineModel<boolean>('open', { required: true })
/** `roles` (the page's role list) only names the roles. */
const props = defineProps<{ user: User | null; roles: Role[]; roleName: (key: string) => string }>()
const emit = defineEmits<{ (e: 'saved'): void }>()
const { t } = useI18n()
const managed = useAssignableRoles()
const saving = ref(false)
const selected = ref<ChoiceOption['value'][]>([])

watch(open, (v) => {
  if (!v) return
  selected.value = [...(props.user?.roles || [])]
  void managed.load()
})

// The managed roles, plus the roles the user holds that are not: those stay
// checked and locked and go back unchanged (the server checks the difference).
// A managed role the caller may not grant can be kept but not added.
const choices = computed<ChoiceOption[]>(() => {
  const held = props.user?.roles || []
  const locked = held.filter((k) => !managed.get(k))
  return [
    ...managed.roles.value.map((r) => ({
      value: r.key,
      label: lt(r.name) || r.key,
      description: r.grantable ? undefined : t('users.roleNotGrantable', { keys: [...(r.missing || []), ...(r.missing_assignable || [])].join(', ') || r.key }),
      disabled: !r.grantable && !held.includes(r.key)
    })),
    ...locked.map((k) => ({ value: k, label: props.roleName(k), description: t('users.roleLocked'), disabled: true }))
  ]
})

/** Checking supplier checks the default role with it, as when creating a user. */
function select(v: ChoiceOption['value'][]) {
  const added = v.includes(SUPPLIER_ROLE) && !selected.value.includes(SUPPLIER_ROLE)
  selected.value = added ? withSupplierUser(v.map(String), managed.assignable(DEFAULT_ROLE)) : v
}

async function submit() {
  if (!props.user) return
  saving.value = true
  try {
    await api.put(`/users/${props.user.id}/roles`, { role_keys: selected.value.map(String) })
    toast(t('common.updated'), 'success')
    open.value = false
    emit('saved')
  } catch (e) {
    notifyError(e)
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <SFormModal v-model:open="open" :title="t('users.assignRolesTitle', { name: user?.email || '' })" :loading="saving" :enter-submit="false" @submit="submit">
    <SChoiceCards v-if="choices.length" :model-value="selected" multiple :cols="1" :options="choices" :aria-label="t('users.roles')" data-testid="user-roles-choices" @update:model-value="select($event as ChoiceOption['value'][])">
      <template v-for="o in choices" :key="o.value" #[`option-${o.value}`]>
        <span class="mt-1 flex items-center gap-2">
          <SHint inline size="xs" class="font-mono">{{ o.value }}</SHint>
          <SBadge v-if="roles.find((r) => r.key === o.value)?.superuser" size="xs" tone="accent">{{ t('users.superuser') }}</SBadge>
        </span>
      </template>
    </SChoiceCards>
    <SHint v-else>{{ t('users.noManagedRoles') }}</SHint>
  </SFormModal>
</template>
