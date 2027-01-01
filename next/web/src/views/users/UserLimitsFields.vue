<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import { SField, SHint, SInput } from '@sub2api/ui'
import { USER_LIMITS, type UserLimitsForm } from './userLimits'

// The rate caps of a user, shared by all of its API keys; an empty field is unlimited.
const form = defineModel<UserLimitsForm>({ required: true })
defineProps<{ errors?: Record<string, string>; disabled?: boolean }>()
const { t } = useI18n()
</script>

<template>
  <div class="space-y-2" data-testid="user-limits-fields">
    <div class="grid gap-3 sm:grid-cols-2">
      <SField v-for="l in USER_LIMITS" :key="l.field" :label="t(l.label)" :error="errors?.[l.field]">
        <SInput v-model.number="form[l.field]" type="number" min="0" :placeholder="t('common.unlimited')" :disabled="disabled" :data-testid="`user-limit-${l.field}`" />
      </SField>
    </div>
    <SHint size="xs">{{ t('users.limits.hint') }}</SHint>
  </div>
</template>
