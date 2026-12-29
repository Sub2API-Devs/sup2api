<script setup lang="ts">
// A pending issue of an account in words, with the page to act on when the upstream named one.
// Slot actions: what the plugin offers to do about it.
import { computed } from 'vue'
import { SAlert, SHint } from '@sub2api/ui'
import { accountIssueLink, type AccountIssue } from './accountIssue'
import HubExternalLink from './HubExternalLink.vue'
import type { HubUi } from './hubUi'
import { issueDescription } from './issueDescription'

const props = defineProps<{ ui: HubUi; issue: AccountIssue; testid?: string }>()
const t = props.ui.t
const TITLES = {
  account_banned: 'issue.bannedTitle',
  verification_required: 'issue.verifyTitle',
  proxy_sync_rejected: 'issue.proxyTitle'
}
const link = computed(() => accountIssueLink(props.issue))
const id = computed(() => props.testid ?? props.ui.id('issue-alert'))
</script>

<template>
  <SAlert
    :tone="issue.code === 'account_banned' ? 'danger' : 'warning'"
    :title="t(TITLES[issue.code])"
    :data-testid="id"
    :data-issue="issue.code"
  >
    <div :class="ui.cls('stack')">
      <span :class="ui.cls('break')">{{ issueDescription(ui, issue) }}</span>
      <div v-if="link" :class="ui.cls('row')">
        <HubExternalLink
          :ui="ui"
          :url="link.url"
          :label="link.action === 'appeal' ? t('issue.openAppealUrl') : t('issue.openVerifyUrl')"
          :copy-label="t('issue.copyUrl')"
          :testid="`${id}-link`"
        />
      </div>
      <SHint v-else-if="issue.code !== 'proxy_sync_rejected'" size="xs" :data-testid="`${id}-no-url`">{{ t('issue.noSafeUrl') }}</SHint>
      <div v-if="$slots.actions" :class="ui.cls('row')"><slot name="actions" /></div>
    </div>
  </SAlert>
</template>
