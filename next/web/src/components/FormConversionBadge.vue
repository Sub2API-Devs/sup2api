<script setup lang="ts">
// A form conversion (CONTRACTS §155): one API in its other stream mode,
// lossless and the core's, not a conversion between protocols.
import { useI18n } from 'vue-i18n'
import { SBadge } from '@sub2api/ui'

defineProps<{ size?: 'xs' | 'sm' }>()
const { t } = useI18n()
</script>

<template>
  <SBadge tone="info" :size="size" :title="t('accounts.conversion.formHint')" data-testid="conversion-form">{{ t('accounts.conversion.form') }}</SBadge>
</template>
