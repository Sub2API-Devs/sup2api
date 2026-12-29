<script setup lang="ts">
// account.detail.tabs slot (`AntigravityAccountTab`):
// Displays remote antigravity-hub status, subscription plan, Cloud project_id,
// quota windows, egress IP / /24 subnet / ASN health report, Google One family
// group correlation, safe HTTPS verification/appeal links, and inline recovery probe.
import { computed, ref, watch } from 'vue'
import {
  SAlert,
  SBadge,
  SButton,
  SCard,
  SChip,
  SCopyButton,
  SDescItem,
  SDescriptions,
  SHint,
  SIcon,
  SIPAddress,
  SLink,
  SSpinner,
  SStatusBadge
} from '@sub2api/ui'
import { accountIssueLink, accountIssueText, parseAccountIssue, type AccountIssue } from './accountIssue'
import AntigravityIssueModal from './AntigravityIssueModal.vue'
import { classifyPlan, egressAlertOf, familyAlertOf, setCachedAccountIssue, syncCachesFromRemoteView } from './caches'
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

const props = defineProps<{ account: { id: number; name?: string; status?: string } }>()
const emit = defineEmits<{ (e: 'changed'): void }>()

const host = useAntigravityHost()
const t = host.t

const canManage = computed(
  () => Boolean(host.permissions?.has?.('antigravity:manage') || host.permissions?.has?.('plugin:manage'))
)

const loading = ref(false)
const remote = ref<RemoteAccountView | null>(null)
const remoteFailure = ref<unknown>(null)
const rawIssue = ref<AccountIssueWire | null>(null)
const probing = ref(false)
const probeResponse = ref<IssueProbeResponse | null>(null)
const probeFailure = ref<unknown>(null)
const recoveryModalOpen = ref(false)

let loadSeq = 0

const remoteWarning = computed(() =>
  remoteFailure.value === null ? '' : errorMessage(remoteFailure.value, t('settings.remoteUnknownReason'))
)
const probeErrorText = computed(() =>
  probeFailure.value === null ? '' : errorMessage(probeFailure.value, t('actionFailed'))
)

const currentIssue = computed<AccountIssue | null>(() => parseAccountIssue(rawIssue.value))
const safeActionLink = computed(() => (currentIssue.value ? accountIssueLink(currentIssue.value) : null))

const issueDescription = computed(() => {
  const iss = currentIssue.value
  if (!iss) return ''
  return (
    accountIssueText(iss, currentBilingualSide()) ||
    t(iss.code === 'account_banned' ? 'issue.bannedDefaultMsg' : 'issue.verifyDefaultMsg')
  )
})

const plan = computed(() => classifyPlan(remote.value?.plan_type, remote.value?.plan_label))
const egress = computed(() => remote.value?.egress ?? null)
const egressAlert = computed(() => egressAlertOf(egress.value))
const family = computed(() => remote.value?.family_group ?? null)
const familyAlert = computed(() => familyAlertOf(family.value))

const locationText = computed(() => {
  const e = egress.value
  if (!e) return ''
  return [e.country, e.region, e.city].filter(Boolean).join(' / ')
})

const asnKindRiskText = computed(() => {
  const e = egress.value
  if (!e) return ''
  return [e.asn_kind, e.asn_risk].filter(Boolean).join(' · ')
})

function deriveRemoteIssue(view?: RemoteAccountView | null): AccountIssueWire | null {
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

async function load() {
  const id = props.account.id
  const seq = ++loadSeq
  loading.value = true
  remoteFailure.value = null
  try {
    const [remoteRes, issueRes] = await Promise.all([
      fetchRemoteAccount(id),
      summarizeIssues([id]).catch(() => ({ accounts: {} as Record<string, AccountIssueWire> }))
    ])
    if (seq !== loadSeq || props.account.id !== id) return
    if (remoteRes?.reachable && remoteRes.account) {
      remote.value = remoteRes.account
      syncCachesFromRemoteView(id, remoteRes.account)
    } else {
      remote.value = null
      remoteFailure.value = remoteRes && !remoteRes.reachable && remoteRes.warning ? remoteRes.warning : null
    }
    const found = issueRes?.accounts?.[String(id)] ?? deriveRemoteIssue(remoteRes?.account)
    rawIssue.value = found ?? null
    setCachedAccountIssue(id, found ?? null)
  } catch (e) {
    if (seq === loadSeq && props.account.id === id) {
      remote.value = null
      remoteFailure.value = e
    }
  } finally {
    if (seq === loadSeq && props.account.id === id) loading.value = false
  }
}

watch(() => props.account.id, () => {
  probeResponse.value = null
  probeFailure.value = null
  void load()
}, { immediate: true })

async function runInlineProbe() {
  const id = props.account.id
  if (!id || probing.value) return
  const hadIssue = currentIssue.value !== null
  probing.value = true
  probeFailure.value = null
  probeResponse.value = null
  try {
    const res = await probeAccountIssue({ account_id: id })
    if (props.account.id !== id) return
    probeResponse.value = res
    rawIssue.value = res.issue ?? null
    setCachedAccountIssue(id, res.issue ?? null)
    if (res.restored) {
      host.toast?.(t('issueModal.restoredToast'), 'success')
      emit('changed')
    } else if (res.probe.ok && hadIssue) {
      emit('changed')
    }
    await load()
  } catch (e) {
    if (props.account.id === id) probeFailure.value = e
  } finally {
    probing.value = false
  }
}

function onModalChanged() {
  emit('changed')
  void load()
}
</script>

<template>
  <div class="antigravity-stack" data-testid="antigravity-account-tab">
    <div class="antigravity-between">
      <div class="antigravity-row">
        <SStatusBadge v-if="remote?.status" :status="remote.status" size="sm" />
        <SChip v-if="plan.shortText" size="xs" :tone="plan.chipTone">{{ plan.shortText }}</SChip>
        <SBadge v-if="remote" size="xs" :tone="remote.session_active ? 'success' : 'gray'" dot>
          {{ t(remote.session_active ? 'tab.sessionActive' : 'tab.sessionIdle') }}
        </SBadge>
      </div>
      <div class="antigravity-row">
        <SButton size="sm" icon="refresh" :loading="loading" data-testid="antigravity-tab-refresh" @click="load">
          {{ t('tab.refresh') }}
        </SButton>
        <SButton
          v-if="canManage"
          size="sm"
          icon="shield"
          data-testid="antigravity-tab-open-modal"
          @click="recoveryModalOpen = true"
        >
          {{ t('tab.openRecoveryModal') }}
        </SButton>
        <SButton
          v-if="canManage && !currentIssue"
          size="sm"
          variant="secondary"
          icon="play"
          :loading="probing"
          data-testid="antigravity-tab-manual-probe"
          @click="runInlineProbe"
        >
          {{ t('issueModal.manualProbe') }}
        </SButton>
      </div>
    </div>

    <SAlert
      v-if="remoteWarning"
      tone="warning"
      dense
      :title="t('current.remoteWarningTitle')"
      data-testid="antigravity-tab-remote-warning"
    >
      <span class="antigravity-break">{{ remoteWarning }}</span>
    </SAlert>

    <!-- Pending Verification / Ban Recovery Card -->
    <SAlert
      v-if="currentIssue"
      :tone="currentIssue.code === 'account_banned' ? 'danger' : 'warning'"
      :title="t(currentIssue.code === 'account_banned' ? 'issue.bannedTitle' : 'issue.verifyTitle')"
      data-testid="antigravity-tab-issue"
    >
      <div class="antigravity-stack">
        <span class="antigravity-break">{{ issueDescription }}</span>
        <div v-if="safeActionLink" class="antigravity-row">
          <SLink :href="safeActionLink.url" external class="antigravity-link" data-testid="antigravity-tab-issue-link">
            <SIcon name="external" class="antigravity-icon" />
            {{ t(safeActionLink.action === 'appeal' ? 'issue.openAppealUrl' : 'issue.openVerifyUrl') }}
          </SLink>
          <SCopyButton :text="safeActionLink.url" :label="t('issue.copyUrl')" size="xs" variant="secondary" />
        </div>
        <SHint v-else size="xs">{{ t('issue.noSafeUrl') }}</SHint>
        <div v-if="canManage" class="antigravity-row">
          <SButton
            size="sm"
            variant="primary"
            icon="shield"
            :loading="probing"
            data-testid="antigravity-tab-probe-btn"
            @click="runInlineProbe"
          >
            {{ t('issueModal.probeAndRestore') }}
          </SButton>
        </div>
      </div>
    </SAlert>

    <!-- Inline Probe Feedback -->
    <div v-if="probeResponse" data-testid="antigravity-tab-probe-result">
      <SAlert v-if="probeResponse.restored" tone="success" dense :title="t('issueModal.restoredTitle')">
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
        dense
        :title="t('issueModal.manualDisabledTitle')"
      >
        {{ t('issueModal.manualDisabledDetail') }}
      </SAlert>
      <SAlert v-else-if="probeResponse.probe.ok" tone="success" dense :title="t('issueModal.probeOkTitle')">
        {{
          t('issueModal.probeOkDetail', {
            model: probeResponse.probe.response_model || probeResponse.probe.model || 'gemini-2.5-flash',
            ms: probeResponse.probe.latency_ms ?? 0
          })
        }}
      </SAlert>
      <SAlert v-else tone="warning" dense :title="t('issueModal.probeFailedTitle')">
        <span class="antigravity-break">{{ localizeMessage(probeResponse.message || probeResponse.probe.message || '') }}</span>
      </SAlert>
    </div>

    <SAlert v-if="probeErrorText" tone="danger" dense data-testid="antigravity-tab-probe-error">
      <span class="antigravity-break">{{ probeErrorText }}</span>
    </SAlert>

    <SSpinner v-if="loading && !remote" block />

    <template v-if="remote">
      <!-- 1. Overview & Project Card -->
      <SCard :title="t('tab.overviewTitle')" variant="flat" data-testid="antigravity-tab-overview">
        <SDescriptions dense label-width="9.5rem">
          <SDescItem :label="t('tab.remoteStatus')">
            <SStatusBadge :status="remote.status || 'unknown'" size="xs" />
          </SDescItem>
          <SDescItem :label="t('current.email')" :value="remote.email || t('current.unknown')" />
          <SDescItem :label="t('current.projectId')">
            <span v-if="remote.project_id" class="antigravity-row-nowrap" data-testid="antigravity-tab-project-id">
              <span class="antigravity-mono">{{ remote.project_id }}</span>
              <SCopyButton :text="remote.project_id" icon-only size="xs" />
            </span>
            <span v-else class="antigravity-subtle">—</span>
          </SDescItem>
          <SDescItem
            v-if="remote.remote_account_id ?? remote.id"
            :label="t('current.remoteAccountId')"
            :value="`#${remote.remote_account_id ?? remote.id}`"
            mono
          />
          <SDescItem v-if="remote.key_prefix" :label="t('tab.keyPrefix')" :value="remote.key_prefix" mono />
          <SDescItem :label="t('tab.proxy')" :value="remote.proxy_display || t('tab.proxyNone')" mono />
          <SDescItem
            v-if="typeof remote.total_requests === 'number'"
            :label="t('tab.totalRequests')"
            :value="String(remote.total_requests)"
          />
          <SDescItem v-if="remote.last_error" :label="t('tab.lastError')" :value="remote.last_error" />
          <SDescItem v-if="remote.quota?.windows?.length" :label="t('tab.quotaWindows')">
            <div class="antigravity-row">
              <SBadge
                v-for="w in remote.quota.windows"
                :key="w.key"
                size="xs"
                :tone="w.used_percent >= 90 ? 'danger' : w.used_percent >= 75 ? 'warning' : 'info'"
              >
                {{ w.key }}: {{ Math.round(w.used_percent) }}%
              </SBadge>
            </div>
          </SDescItem>
        </SDescriptions>
      </SCard>

      <!-- 2. Egress IP / /24 / ASN Health Card -->
      <SCard :title="t('tab.egressTitle')" variant="flat" data-testid="antigravity-tab-egress">
        <template v-if="egress">
          <div class="antigravity-stack">
            <SDescriptions dense label-width="9.5rem">
              <SDescItem :label="t('tab.egressIp')">
                <SIPAddress :value="egress.ip" />
              </SDescItem>
              <SDescItem :label="t('tab.egressSubnet')">
                <div class="antigravity-row">
                  <span class="antigravity-mono" data-testid="antigravity-tab-subnet">{{ egress.subnet24 || '—' }}</span>
                  <SBadge
                    v-if="egress.subnet_peers?.length"
                    size="xs"
                    tone="warning"
                    data-testid="antigravity-tab-subnet-peers"
                  >
                    {{ t('tab.egressSubnetPeers', { n: egress.subnet_peers.length }) }}
                  </SBadge>
                </div>
              </SDescItem>
              <SDescItem :label="t('tab.egressAsn')" :value="egress.asn_label || egress.org || '—'" />
              <SDescItem v-if="asnKindRiskText" :label="t('tab.egressKindRisk')">
                <SBadge size="xs" :tone="egressAlert?.tone ?? 'info'">{{ asnKindRiskText }}</SBadge>
              </SDescItem>
              <SDescItem v-if="egress.verdict" :label="t('tab.egressVerdict')">
                <SBadge size="xs" :tone="egressAlert?.tone ?? 'success'" dot>{{ egress.verdict }}</SBadge>
              </SDescItem>
              <SDescItem v-if="egress.tainted_by" :label="t('tab.egressTaintedBy')">
                <SBadge size="xs" tone="danger">{{ egress.tainted_by }}</SBadge>
              </SDescItem>
              <SDescItem v-if="locationText" :label="t('tab.egressLocation')" :value="locationText" />
            </SDescriptions>

            <ul v-if="egress.warnings?.length" class="antigravity-warning-list" data-testid="antigravity-tab-egress-warnings">
              <li v-for="(w, idx) in egress.warnings" :key="idx">{{ w }}</li>
            </ul>
          </div>
        </template>
        <SHint v-else size="xs" data-testid="antigravity-tab-egress-empty">{{ t('tab.egressEmpty') }}</SHint>
      </SCard>

      <!-- 3. Google One Family Group Correlation Card -->
      <SCard :title="t('tab.familyTitle')" variant="flat" data-testid="antigravity-tab-family">
        <template v-if="family">
          <SDescriptions dense label-width="9.5rem">
            <SDescItem :label="t('tab.familyStatus')">
              <SBadge
                size="xs"
                :tone="familyAlert?.tone ?? 'success'"
                dot
                data-testid="antigravity-tab-family-status"
              >
                {{
                  t(
                    family.has_banned_peer
                      ? 'tab.familyBannedPeer'
                      : family.peer_ids?.length
                        ? 'tab.familyHasPeers'
                        : 'tab.familyClean'
                  )
                }}
              </SBadge>
            </SDescItem>
            <SDescItem
              v-if="family.peer_emails?.length || family.peer_ids?.length"
              :label="t('tab.familyPeers')"
              :value="(family.peer_emails?.length ? family.peer_emails : family.peer_ids?.map((n) => `#${n}`))?.join(', ')"
              mono
            />
            <SDescItem
              v-if="family.banned_peer_ids?.length"
              :label="t('tab.familyBannedIds')"
              :value="family.banned_peer_ids.map((n) => `#${n}`).join(', ')"
              mono
            />
            <SDescItem v-if="family.reset_at" :label="t('tab.familyResetAt')" :value="family.reset_at" mono />
          </SDescriptions>
          <SHint v-if="family.message" size="xs" :tone="family.has_banned_peer ? 'danger' : 'warning'">
            {{ family.message }}
          </SHint>
        </template>
        <SHint v-else size="xs" data-testid="antigravity-tab-family-empty">{{ t('tab.familyEmpty') }}</SHint>
      </SCard>
    </template>

    <AntigravityIssueModal
      v-if="canManage && recoveryModalOpen"
      v-model:open="recoveryModalOpen"
      :account="account"
      @changed="onModalChanged"
    />
  </div>
</template>
