<script setup lang="ts">
// Interactive verification & recovery modal (manifest ui.accountActions[].component = "AntigravityIssueModal"):
// - Displays pending `verification_required` or `account_banned` issue details
// - Renders an HTTPS-only external link button validated via `safeIssueUrl`
// - Triggers `POST /issue/probe` to verify recovery and automatically restore scheduling (`restored: true`)
// - Provides a friendly empty state with manual probe capability when no issue is recorded
import { computed, ref, watch } from 'vue'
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
import { accountIssueLink, accountIssueText, parseAccountIssue, type AccountIssue } from './accountIssue'
import { accountIssueOf, setCachedAccountIssue, syncCachesFromRemoteView } from './caches'
import {
  currentBilingualSide,
  errorMessage,
  fetchRemoteAccount,
  localizeMessage,
  probeAccountIssue,
  summarizeIssues,
  useAntigravityHost,
  type AccountIssueWire,
  type IssueProbeResponse,
  type RemoteAccountView
} from './host'

const props = defineProps<{
  open: boolean
  account: { id: number; name?: string; status?: string } | null
}>()

const emit = defineEmits<{
  (e: 'update:open', v: boolean): void
  (e: 'changed'): void
}>()

const host = useAntigravityHost()
const t = host.t

const loading = ref(false)
const loadError = ref<unknown>(null)
const probing = ref(false)
const probeFailure = ref<unknown>(null)
const probeResponse = ref<IssueProbeResponse | null>(null)
const rawIssue = ref<AccountIssueWire | null>(null)
const effectiveStatus = ref('')

let loadSeq = 0

const accountLabel = computed(() => {
  const a = props.account
  if (!a) return ''
  return a.name || `#${a.id}`
})

const loadErrorText = computed(() => (loadError.value ? errorMessage(loadError.value, t('actionFailed')) : ''))
const probeErrorText = computed(() => (probeFailure.value ? errorMessage(probeFailure.value, t('actionFailed')) : ''))

const currentIssue = computed<AccountIssue | null>(() => parseAccountIssue(rawIssue.value))
const safeActionLink = computed(() => (currentIssue.value ? accountIssueLink(currentIssue.value) : null))

const issueDescription = computed(() => {
  const iss = currentIssue.value
  if (!iss) return ''
  const text = accountIssueText(iss, currentBilingualSide())
  if (text) return text
  return t(iss.code === 'account_banned' ? 'issue.bannedDefaultMsg' : 'issue.verifyDefaultMsg')
})

const probeFailedText = computed(() => {
  const res = probeResponse.value
  if (!res || res.probe.ok) return ''
  const raw = res.message || res.probe.message || ''
  return raw ? localizeMessage(raw) : t('actionFailed')
})

function deriveRemoteFallbackIssue(view?: RemoteAccountView | null): AccountIssueWire | null {
  if (!view) return null
  if (view.status === 'banned' || view.appeal_url) {
    return {
      code: 'account_banned',
      message: view.status_reason || view.last_error || '',
      appeal_url: view.appeal_url
    }
  }
  if (view.status === 'verification_required' || view.verify_url) {
    return {
      code: 'verification_required',
      message: view.status_reason || view.last_error || '',
      verify_url: view.verify_url
    }
  }
  return null
}

async function init() {
  const a = props.account
  if (!a) return
  const seq = ++loadSeq
  loading.value = true
  loadError.value = null
  probeFailure.value = null
  probeResponse.value = null
  effectiveStatus.value = a.status ?? ''
  const cached = accountIssueOf(a.id)
  rawIssue.value = cached
    ? {
        code: cached.code,
        message: cached.message,
        verify_url: cached.verify_url,
        appeal_url: cached.appeal_url
      }
    : null

  try {
    const [issueRes, remoteRes] = await Promise.all([
      summarizeIssues([a.id]),
      fetchRemoteAccount(a.id).catch(() => null)
    ])
    if (seq !== loadSeq || props.account?.id !== a.id) return
    if (remoteRes?.reachable && remoteRes.account) {
      syncCachesFromRemoteView(a.id, remoteRes.account)
    }
    const found = issueRes?.accounts?.[String(a.id)] ?? deriveRemoteFallbackIssue(remoteRes?.account)
    rawIssue.value = found ?? null
    setCachedAccountIssue(a.id, found ?? null)
  } catch (e) {
    if (seq === loadSeq) loadError.value = e
  } finally {
    if (seq === loadSeq) loading.value = false
  }
}

watch(
  () => [props.open, props.account?.id] as const,
  ([isOpen], prev) => {
    if (isOpen && (!prev?.[0] || prev[1] !== props.account?.id)) {
      void init()
    }
  },
  { immediate: true }
)

async function runProbe() {
  const a = props.account
  if (!a || probing.value) return
  const hadIssueBefore = currentIssue.value !== null
  probing.value = true
  probeFailure.value = null
  probeResponse.value = null
  try {
    const res = await probeAccountIssue({ account_id: a.id })
    if (props.account?.id !== a.id) return
    probeResponse.value = res
    if (res.status) effectiveStatus.value = res.status
    rawIssue.value = res.issue ?? null
    setCachedAccountIssue(a.id, res.issue ?? null)
    if (res.restored) {
      host.toast?.(t('issueModal.restoredToast'), 'success')
      emit('changed')
    } else if (res.probe.ok && hadIssueBefore) {
      emit('changed')
    }
  } catch (e) {
    if (props.account?.id === a.id) probeFailure.value = e
  } finally {
    probing.value = false
  }
}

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
          <SStatusBadge :status="effectiveStatus || account.status || 'active'" size="sm" />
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

        <!-- Probe result feedback -->
        <div v-if="probeResponse" data-testid="antigravity-issue-probe-result">
          <SAlert
            v-if="probeResponse.restored"
            tone="success"
            :title="t('issueModal.restoredTitle')"
            data-testid="antigravity-issue-restored"
          >
            {{
              t('issueModal.restoredDetail', {
                model: probeResponse.probe.response_model || probeResponse.probe.model || 'gemini-2.5-flash',
                ms: probeResponse.probe.latency_ms ?? 0
              })
            }}
          </SAlert>
          <SAlert
            v-else-if="probeResponse.probe.ok && probeResponse.status === 'disabled'"
            tone="info"
            :title="t('issueModal.manualDisabledTitle')"
            data-testid="antigravity-issue-manual-disabled"
          >
            {{ t('issueModal.manualDisabledDetail') }}
          </SAlert>
          <SAlert
            v-else-if="probeResponse.probe.ok"
            tone="success"
            :title="t('issueModal.probeOkTitle')"
            data-testid="antigravity-issue-probe-ok"
          >
            {{
              t('issueModal.probeOkDetail', {
                model: probeResponse.probe.response_model || probeResponse.probe.model || 'gemini-2.5-flash',
                ms: probeResponse.probe.latency_ms ?? 0
              })
            }}
          </SAlert>
          <SAlert
            v-else
            tone="warning"
            :title="t('issueModal.probeFailedTitle')"
            data-testid="antigravity-issue-probe-failed"
          >
            <span class="antigravity-break">{{ probeFailedText }}</span>
          </SAlert>
        </div>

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
