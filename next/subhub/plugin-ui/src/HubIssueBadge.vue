<script setup lang="ts">
// account.list.quota slot: marks an account with a pending issue. A click shows it; the dialog slot replaces the
// plain dialog. While the account is active the badge is only a hint.
import { computed, ref, watch } from 'vue'
import { SBadge, SChip, SModal, type StatusTone } from '@sub2api/ui'
import { accountIssueText, type AccountIssues } from './accountIssue'
import HubIssueAlert from './HubIssueAlert.vue'
import type { HubUi } from './hubUi'

const props = withDefaults(
  defineProps<{
    ui: HubUi
    issues: AccountIssues
    account: { id: number; name?: string; status?: string }
    clickable?: boolean
  }>(),
  { clickable: true }
)

const t = props.ui.t
const open = ref(false)
const issue = computed(() => props.issues.of(props.account.id))
const hintOnly = computed(() => !props.account.status || props.account.status === 'active')

const view = computed<{ tone: StatusTone; label: string } | null>(() => {
  switch (issue.value?.code) {
    case 'account_banned':
      return hintOnly.value
        ? { tone: 'warning', label: t('issue.badgeBannedHint') }
        : { tone: 'danger', label: t('issue.badgeBanned') }
    case 'verification_required':
      return hintOnly.value ? { tone: 'info', label: t('issue.badgeVerifyHint') } : { tone: 'warning', label: t('issue.badgeVerify') }
    case 'proxy_sync_rejected':
      return { tone: 'warning', label: t('issue.badgeProxy') }
    default:
      return null
  }
})
const title = computed(() => (issue.value && accountIssueText(issue.value, props.ui.side())) || view.value?.label)

// A list reload hands every row a new object: ask again then.
watch(
  () => props.account,
  (a) => props.issues.request(a.id),
  { immediate: true }
)
</script>

<template>
  <span
    v-if="issue && view"
    :class="ui.cls('inline-badges')"
    :title="title"
    :data-testid="ui.id('issue-badge')"
    :data-issue="issue.code"
    :data-state="hintOnly ? 'hint' : 'disabled'"
  >
    <SChip v-if="clickable" size="xs" icon="shield" clickable :tone="view.tone" :data-testid="ui.id('issue-trigger')" @click="open = true">
      {{ view.label }}
    </SChip>
    <SBadge v-else size="xs" :tone="view.tone === 'neutral' ? 'gray' : view.tone" dot :data-testid="ui.id('issue-static')">
      {{ view.label }}
    </SBadge>
    <template v-if="clickable && open">
      <slot name="dialog" :close="() => (open = false)">
        <SModal v-model:open="open" :title="t('issue.modalTitle', { name: account.name || `#${account.id}` })">
          <HubIssueAlert :ui="ui" :issue="issue" />
        </SModal>
      </slot>
    </template>
  </span>
</template>
