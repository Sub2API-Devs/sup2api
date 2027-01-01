<script setup lang="ts">
// A key's live concurrency, RPM and TPM against its caps; a key that takes no
// requests (switched off, expired) is muted.
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import type { ApiKey } from '@/api/types'
import RateLimitsCell from '@/components/limits/RateLimitsCell.vue'
import { keyState } from './keyState'

const props = defineProps<{ apiKey: ApiKey }>()
const { t } = useI18n()
const inactive = computed(() => ['disabled', 'expired'].includes(keyState(props.apiKey)))
</script>

<template>
  <RateLimitsCell :subject="apiKey" :name="apiKey.name" :hint="t('apikeys.limits.detail.hint')" :muted="inactive" testid="key-limits" />
</template>
