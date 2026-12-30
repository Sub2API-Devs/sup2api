<script setup lang="ts">
// account.list.quota slot (all account types): a ban, a verification or a proxy Grok Hub refused.
import { HubIssueBadge } from '@subhub/plugin-ui'
import { accountIssues, hubUi } from './host'

defineProps<{ account: { id: number; name?: string; status?: string } }>()
</script>

<template>
  <HubIssueBadge :ui="hubUi" :issues="accountIssues" :account="account" />
</template>
