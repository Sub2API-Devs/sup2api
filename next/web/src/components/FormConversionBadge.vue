<script setup lang="ts">
// A form conversion (CONTRACTS §156.5): an endpoint served by its form
// partner, the endpoint of the same protocol answering in the other stream
// form; lossless and the core's, not a conversion between protocols.
import { useI18n } from 'vue-i18n'
import { SBadge } from '@sub2api/ui'

defineProps<{ size?: 'xs' | 'sm' }>()
const { t } = useI18n()
</script>

<template>
  <SBadge tone="info" :size="size" :title="t('accounts.conversion.formHint')" data-testid="conversion-form">{{ t('accounts.conversion.form') }}</SBadge>
</template>
