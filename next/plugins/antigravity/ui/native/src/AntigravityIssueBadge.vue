<script setup lang="ts">
// account.list.quota slot (`AntigravityIssueBadge`):
// Renders a prominent badge when an account has a pending `verification_required`
// or `account_banned` issue, combining `account.status` to distinguish disabled
// locks (`status !== 'active'`) from active warning-only hints (`status === 'active'`).
import { computed, ref, watch } from 'vue'
import { SBadge, SChip, type StatusTone, type Tone } from '@sub2api/ui'
import { accountIssueText } from './accountIssue'
import AntigravityIssueModal from './AntigravityIssueModal.vue'
import { accountIssueOf, requestAccountIssue } from './caches'
import { currentBilingualSide, useAntigravityHost } from './host'

const props = defineProps<{ account: { id: number; name?: string; status?: string } }>()
const host = useAntigravityHost()
const t = host.t

const modalOpen = ref(false)
const issue = computed(() => accountIssueOf(props.account.id))
const isHintOnly = computed(() => !props.account.status || props.account.status === 'active')
const canManage = computed(
  () => Boolean(host.permissions?.has?.('antigravity:manage') || host.permissions?.has?.('plugin:manage'))
)

const badgeTone = computed<Tone>(() => {
  if (!issue.value) return 'gray'
  if (issue.value.code === 'account_banned') {
    return isHintOnly.value ? 'warning' : 'danger'
  }
  return isHintOnly.value ? 'info' : 'warning'
})

const chipTone = computed<StatusTone>(() => {
  if (!issue.value) return 'neutral'
  if (issue.value.code === 'account_banned') {
    return isHintOnly.value ? 'warning' : 'danger'
  }
  return isHintOnly.value ? 'info' : 'warning'
})

const badgeLabel = computed(() => {
  if (!issue.value) return ''
  if (issue.value.code === 'account_banned') {
    return t(isHintOnly.value ? 'issue.badgeBannedHint' : 'issue.badgeBanned')
  }
  return t(isHintOnly.value ? 'issue.badgeVerifyHint' : 'issue.badgeVerify')
})

const hoverTitle = computed(() => {
  if (!issue.value) return ''
  return accountIssueText(issue.value, currentBilingualSide()) || badgeLabel.value
})

watch(
  () => props.account,
  (a) => requestAccountIssue(a.id),
  { immediate: true }
)
</script>

<template>
  <span
    v-if="issue"
    class="antigravity-inline-badges"
    :title="hoverTitle"
    data-testid="antigravity-issue-badge"
    :data-issue="issue.code"
    :data-state="isHintOnly ? 'hint' : 'disabled'"
  >
    <SChip
      v-if="canManage"
      size="xs"
      icon="shield"
      clickable
      :tone="chipTone"
      data-testid="antigravity-issue-trigger"
      @click="modalOpen = true"
    >
      {{ badgeLabel }}
    </SChip>
    <SBadge v-else size="xs" :tone="badgeTone" dot data-testid="antigravity-issue-static">
      {{ badgeLabel }}
    </SBadge>

    <AntigravityIssueModal
      v-if="canManage && modalOpen"
      v-model:open="modalOpen"
      :account="account"
    />
  </span>
</template>
