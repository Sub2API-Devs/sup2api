<script setup lang="ts">
// Verification and recovery of one account (manifest ui.accountActions[].component): its pending issue, with the page
// to act on, and a live probe that puts the account back into scheduling when it passes.
import { computed, toRef, watch } from 'vue'
import { SAlert, SBadge, SButton, SEmpty, SModal, SSpinner, SStatusBadge } from '@sub2api/ui'
import { HubIssueAlert } from '@subhub/plugin-ui'
import AntigravityProbeResult from './AntigravityProbeResult.vue'
import { errorMessage, hubUi, useAntigravityHost } from './host'
import { useAntigravityIssue } from './useAntigravityIssue'

const props = defineProps<{
  open: boolean
  account: { id: number; name?: string; status?: string } | null
}>()

const emit = defineEmits<{
  (e: 'update:open', v: boolean): void
  (e: 'changed'): void
}>()

const { t } = useAntigravityHost()

const {
  loading,
  issueFailure,
  issue: currentIssue,
  probing,
  probeResponse,
  probeErrorText,
  load,
  probe: runProbe
} = useAntigravityIssue(toRef(props, 'account'), () => emit('changed'))

const accountLabel = computed(() => {
  const a = props.account
  if (!a) return ''
  return a.name || `#${a.id}`
})
const loadErrorText = computed(() =>
  issueFailure.value === null ? '' : errorMessage(issueFailure.value, t('actionFailed'))
)
const BADGES = {
  account_banned: 'issue.badgeBanned',
  verification_required: 'issue.badgeVerify',
  proxy_sync_rejected: 'issue.badgeProxy'
}
const effectiveStatus = computed(() => probeResponse.value?.status || props.account?.status || 'active')

watch(
  () => (props.open ? props.account?.id : undefined),
  (id) => {
    if (id) void load({ keepProbe: false })
  },
  { immediate: true }
)

function close() {
  emit('update:open', false)
}
</script>

<template>
  <SModal
    :open="open"
    :title="t('issue.modalTitle', { name: accountLabel })"
    width="lg"
    @update:open="(v) => (v ? emit('update:open', true) : close())"
  >
    <div v-if="account" class="antigravity-stack" data-testid="antigravity-issue-modal">
      <div class="antigravity-between">
        <span class="antigravity-sub">{{ t('issueModal.accountStatus') }}</span>
        <div class="antigravity-row">
          <SStatusBadge :status="effectiveStatus" size="sm" />
          <SBadge
            v-if="currentIssue"
            size="sm"
            :tone="currentIssue.code === 'account_banned' ? 'danger' : 'warning'"
            dot
            data-testid="antigravity-issue-modal-badge"
          >
            {{ t(BADGES[currentIssue.code]) }}
          </SBadge>
        </div>
      </div>

      <SSpinner v-if="loading" block />
      <SAlert v-else-if="loadErrorText" tone="danger" dense data-testid="antigravity-issue-load-error">
        {{ loadErrorText }}
      </SAlert>

      <template v-else>
        <HubIssueAlert v-if="currentIssue" :ui="hubUi" :issue="currentIssue" testid="antigravity-issue-detail">
          <template #actions>
            <SButton variant="primary" icon="shield" :loading="probing" data-testid="antigravity-issue-probe-btn" @click="runProbe">
              {{ currentIssue.code === 'proxy_sync_rejected' ? t('issueModal.manualProbe') : t('issueModal.probeAndRestore') }}
            </SButton>
          </template>
        </HubIssueAlert>

        <!-- Friendly empty state when no issue is recorded -->
        <div v-else class="antigravity-panel" data-testid="antigravity-issue-empty">
          <SEmpty
            size="sm"
            icon="shield"
            :title="t('issueModal.emptyTitle')"
            :text="t('issueModal.emptyText')"
          >
            <template #actions>
              <SButton
                variant="secondary"
                icon="refresh"
                :loading="probing"
                data-testid="antigravity-issue-manual-probe-btn"
                @click="runProbe"
              >
                {{ t('issueModal.manualProbe') }}
              </SButton>
            </template>
          </SEmpty>
        </div>

        <AntigravityProbeResult v-if="probeResponse" :response="probeResponse" data-testid="antigravity-issue-probe-result" />

        <SAlert v-if="probeErrorText" tone="danger" dense data-testid="antigravity-issue-probe-error">
          <span class="antigravity-break">{{ probeErrorText }}</span>
        </SAlert>
      </template>
    </div>

    <template #footer>
      <SButton data-testid="antigravity-issue-close" @click="close">{{ t('issueModal.close') }}</SButton>
    </template>
  </SModal>
</template>
