<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import { SField, SInput } from '@sub2api/ui'
import RateLimitInputs from '@/components/limits/RateLimitInputs.vue'
import type { KeyCapsForm } from './keyLimits'

// The caps of an API key (CONTRACTS §60, §61): the rate caps and the quota.
const form = defineModel<KeyCapsForm>({ required: true })
defineProps<{ errors?: Record<string, string>; disabled?: boolean }>()
const { t } = useI18n()
</script>

<template>
  <RateLimitInputs v-model="form" testid="key-limit" :hint="`${t('apikeys.limits.hint')} ${t('apikeys.quota.hint')}`" :errors="errors" :disabled="disabled">
    <SField :label="t('apikeys.quota.limit')" :error="errors?.quota_limit">
      <SInput v-model.number="form.quota_limit" type="number" min="0" step="0.01" :placeholder="t('common.unlimited')" :disabled="disabled" data-testid="key-limit-quota_limit" />
    </SField>
  </RateLimitInputs>
</template>
