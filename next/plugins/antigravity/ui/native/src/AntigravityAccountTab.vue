<script setup lang="ts">
// account.detail.tabs slot (`AntigravityAccountTab`):
// Displays remote antigravity-hub status, subscription plan, Cloud project_id,
// quota windows, egress IP / /24 subnet / ASN health report, Google One family
// group correlation, safe HTTPS verification/appeal links, and inline recovery probe.
import { computed, ref, toRef, watch } from 'vue'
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
import AntigravityIssueModal from './AntigravityIssueModal.vue'
import AntigravityProbeResult from './AntigravityProbeResult.vue'
import { asnKindOf, asnRiskOf, classifyPlan, egressAlertOf, familyAlertOf, verdictOf } from './caches'
import { errorMessage, localizeMessage, useAntigravityHost } from './host'
import { useAccountIssue } from './useAccountIssue'

const props = defineProps<{ account: { id: number; name?: string; status?: string } }>()
const emit = defineEmits<{ (e: 'changed'): void }>()

const host = useAntigravityHost()
const t = host.t

const canManage = computed(() => host.can('antigravity:manage'))
const recoveryModalOpen = ref(false)

const {
  loading,
  remote,
  remoteFailure,
  issue: currentIssue,
  issueDescription,
  actionLink: safeActionLink,
  probing,
  probeResponse,
  probeErrorText,
  load,
  probe
} = useAccountIssue(toRef(props, 'account'), () => emit('changed'))

const remoteWarning = computed(() =>
  remoteFailure.value === null ? '' : errorMessage(remoteFailure.value, t('settings.remoteUnknownReason'))
)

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

// A value the hub added later is shown as it is.
const asnKindRiskText = computed(() => {
  const e = egress.value
  if (!e) return ''
  const kind = asnKindOf(e)
  const risk = asnRiskOf(e)
  return [kind ? t(`egress.kind.${kind}`) : e.asn_kind, risk ? t(`egress.risk.${risk}`) : e.asn_risk]
    .filter(Boolean)
    .join(' · ')
})

const verdictText = computed(() => {
  const e = egress.value
  if (!e) return ''
  const verdict = verdictOf(e)
  return verdict ? t(`egress.verdict.${verdict}`) : (e.verdict ?? '')
})

const familyResetText = computed(() => {
  const raw = family.value?.reset_at
  return raw ? host.i18n.formatDateTime(raw) || raw : ''
})

watch(() => props.account.id, () => void load(), { immediate: true })

async function runInlineProbe() {
  if (await probe()) await load()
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
        <SButton size="sm" icon="refresh" :loading="loading" data-testid="antigravity-tab-refresh" @click="load()">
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

    <AntigravityProbeResult v-if="probeResponse" :response="probeResponse" dense data-testid="antigravity-tab-probe-result" />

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
          <SDescItem v-if="remote.last_error" :label="t('tab.lastError')" :value="localizeMessage(remote.last_error)" />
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
              <SDescItem :label="t('tab.egressAsn')" :value="localizeMessage(egress.asn_label || egress.org || '—')" />
              <SDescItem v-if="asnKindRiskText" :label="t('tab.egressKindRisk')">
                <SBadge size="xs" :tone="egressAlert?.tone ?? 'info'" data-testid="antigravity-tab-asn-kind">{{ asnKindRiskText }}</SBadge>
              </SDescItem>
              <SDescItem v-if="verdictText" :label="t('tab.egressVerdict')">
                <SBadge size="xs" :tone="egressAlert?.tone ?? 'success'" dot>{{ verdictText }}</SBadge>
              </SDescItem>
              <SDescItem v-if="egress.tainted_by" :label="t('tab.egressTaintedBy')">
                <SBadge size="xs" tone="danger">{{ egress.tainted_by }}</SBadge>
              </SDescItem>
              <SDescItem v-if="locationText" :label="t('tab.egressLocation')" :value="locationText" />
            </SDescriptions>

            <ul v-if="egress.warnings?.length" class="antigravity-warning-list" data-testid="antigravity-tab-egress-warnings">
              <li v-for="(w, idx) in egress.warnings" :key="idx">{{ localizeMessage(w) }}</li>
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
            <SDescItem v-if="familyResetText" :label="t('tab.familyResetAt')" :value="familyResetText" />
          </SDescriptions>
          <SHint v-if="family.message" size="xs" :tone="family.has_banned_peer ? 'danger' : 'warning'">
            {{ localizeMessage(family.message) }}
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
