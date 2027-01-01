<script setup lang="ts">
// The inputs of the rate caps of a key or user; an empty field is unlimited.
// The slot takes further caps into the same grid.
import { useI18n } from 'vue-i18n'
import { SField, SHint, SInput } from '@sub2api/ui'
import { RATE_LIMITS, type RateLimitsForm } from './rateLimitForm'

const form = defineModel<RateLimitsForm>({ required: true })
/** `testid` names the inputs: `<testid>-<field>`. */
defineProps<{ testid: string; hint: string; errors?: Record<string, string>; disabled?: boolean }>()
const { t } = useI18n()
</script>

<template>
  <div class="space-y-2">
    <div class="grid gap-3 sm:grid-cols-2">
      <SField v-for="l in RATE_LIMITS" :key="l.field" :label="t(l.label)" :error="errors?.[l.field]">
        <SInput v-model.number="form[l.field]" type="number" min="0" :placeholder="t('common.unlimited')" :disabled="disabled" :data-testid="`${testid}-${l.field}`" />
      </SField>
      <slot />
    </div>
    <SHint size="xs">{{ hint }}</SHint>
  </div>
</template>
