<script setup lang="ts">
// A user's live concurrency, RPM and TPM over all of its API keys against the
// account's caps; a user that is not active takes no requests and is muted.
import { useI18n } from 'vue-i18n'
import type { User } from '@/api/types'
import RateLimitsCell from '@/components/limits/RateLimitsCell.vue'

defineProps<{ user: User }>()
const { t } = useI18n()
</script>

<template>
  <RateLimitsCell :subject="user" :name="user.email" :hint="t('users.limits.detailHint')" :muted="user.status !== 'active'" testid="user-limits" />
</template>
