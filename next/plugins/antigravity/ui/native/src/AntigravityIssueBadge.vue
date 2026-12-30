<script setup lang="ts">
// account.list.quota slot: a verification, a ban or a proxy antigravity-hub refused. Only antigravity:manage may probe
// the account, so only it gets the recovery dialog.
import { computed } from 'vue'
import { HubIssueBadge } from '@subhub/plugin-ui'
import AntigravityIssueModal from './AntigravityIssueModal.vue'
import { accountIssues, hubUi, useAntigravityHost } from './host'

defineProps<{ account: { id: number; name?: string; status?: string } }>()
const host = useAntigravityHost()
const canManage = computed(() => host.can('antigravity:manage'))
</script>

<template>
  <HubIssueBadge :ui="hubUi" :issues="accountIssues" :account="account" :clickable="canManage">
    <template #dialog="{ close }">
      <AntigravityIssueModal open :account="account" @update:open="close" />
    </template>
  </HubIssueBadge>
</template>
