<script setup lang="ts">
// Interactive verification & recovery modal (manifest ui.accountActions[].component = "AntigravityIssueModal"):
// - Displays pending `verification_required` or `account_banned` issue details
// - Renders an HTTPS-only external link button validated via `safeExternalUrl`
// - Triggers `POST /issue/probe` to verify recovery and automatically restore scheduling (`restored: true`)
// - Provides a friendly empty state with manual probe capability when no issue is recorded
import { computed, toRef, watch } from 'vue'
import {
  SAlert,
  SBadge,
  SButton,
  SCopyButton,
  SEmpty,
  SHint,
  SIcon,
  SInput,
  SLink,
  SModal,
  SSpinner,
  SStatusBadge
} from '@sub2api/ui'
import AntigravityProbeResult from './AntigravityProbeResult.vue'
import { errorMessage, useAntigravityHost } from './host'
import { useAccountIssue } from './useAccountIssue'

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
  issueDescription,
  actionLink: safeActionLink,
  probing,
  probeResponse,
  probeErrorText,
  load,
  probe: runProbe
} = useAccountIssue(toRef(props, 'account'), () => emit('changed'))

const accountLabel = computed(() => {
  const a = props.account
  if (!a) return ''
  return a.name || `#${a.id}`
})
const loadErrorText = computed(() =>
  issueFailure.value === null ? '' : errorMessage(issueFailure.value, t('actionFailed'))
)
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
    :title="t('issueModal.title', { name: accountLabel })"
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
            {{ t(currentIssue.code === 'account_banned' ? 'issue.badgeBanned' : 'issue.badgeVerify') }}
          </SBadge>
        </div>
      </div>

      <SSpinner v-if="loading" block />
      <SAlert v-else-if="loadErrorText" tone="danger" dense data-testid="antigravity-issue-load-error">
        {{ loadErrorText }}
      </SAlert>

      <template v-else>
        <!-- Pending verification / ban state -->
        <div v-if="currentIssue" class="antigravity-stack" data-testid="antigravity-issue-detail">
          <SAlert
            :tone="currentIssue.code === 'account_banned' ? 'danger' : 'warning'"
            :title="t(currentIssue.code === 'account_banned' ? 'issue.bannedTitle' : 'issue.verifyTitle')"
          >
            <span class="antigravity-break">{{ issueDescription }}</span>
          </SAlert>

          <div v-if="safeActionLink" class="antigravity-panel" data-testid="antigravity-issue-link-box">
            <div class="antigravity-row-nowrap">
              <SInput
                :model-value="safeActionLink.url"
                readonly
                mono
                size="sm"
                class="antigravity-grow"
                data-testid="antigravity-issue-url-input"
              />
              <SCopyButton :text="safeActionLink.url" :label="t('issue.copyUrl')" icon-only variant="secondary" size="sm" />
            </div>
            <div class="antigravity-row">
              <SLink
                :href="safeActionLink.url"
                external
                class="antigravity-link"
                data-testid="antigravity-issue-open-url"
              >
                <SIcon name="external" class="antigravity-icon" />
                {{ t(safeActionLink.action === 'appeal' ? 'issue.openAppealUrl' : 'issue.openVerifyUrl') }}
              </SLink>
            </div>
          </div>
          <SHint v-else size="xs" tone="warning" data-testid="antigravity-issue-no-url">
            {{ t('issue.noSafeUrl') }}
          </SHint>

          <div class="antigravity-row">
            <SButton
              variant="primary"
              icon="shield"
              :loading="probing"
              data-testid="antigravity-issue-probe-btn"
              @click="runProbe"
            >
              {{ t('issueModal.probeAndRestore') }}
            </SButton>
          </div>
        </div>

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
