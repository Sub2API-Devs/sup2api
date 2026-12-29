<script setup lang="ts">
// The pending issue of one account, asked for when the account is shown (the edit form, a details tab). Nothing is
// shown without one, nor without the permission to read the plugin's caches.
import { computed, watch } from 'vue'
import type { AccountIssues } from './accountIssue'
import HubIssueAlert from './HubIssueAlert.vue'
import type { HubUi } from './hubUi'

const props = defineProps<{ ui: HubUi; issues: AccountIssues; accountId?: number; allowed: boolean }>()
const issue = computed(() => (props.accountId ? props.issues.of(props.accountId) : null))

watch(
  () => (props.allowed ? props.accountId : undefined),
  (id) => {
    if (id) props.issues.request(id)
  },
  { immediate: true }
)
</script>

<template>
  <HubIssueAlert v-if="issue" :ui="ui" :issue="issue" />
</template>
