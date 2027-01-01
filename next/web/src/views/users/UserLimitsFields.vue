<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import RateLimitInputs from '@/components/limits/RateLimitInputs.vue'
import type { UserLimitsForm } from './userLimits'

// The rate caps of a user, shared by all of its API keys.
const form = defineModel<UserLimitsForm>({ required: true })
defineProps<{ errors?: Record<string, string>; disabled?: boolean }>()
const { t } = useI18n()
</script>

<template>
  <RateLimitInputs v-model="form" testid="user-limit" :hint="t('users.limits.hint')" :errors="errors" :disabled="disabled" data-testid="user-limits-fields" />
</template>
