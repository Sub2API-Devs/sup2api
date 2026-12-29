<script setup lang="ts">
// account.detail.tabs slot (both account types): subscription snapshot,
// effective quota/credits automation policy & recent auto action history, and
// OpenAI's official Codex usage resets.
import { computed, ref, watch } from 'vue'
import { isApiError } from '@sub2api/host'
import {
  SAlert,
  SBadge,
  SButton,
  SDateTime,
  SDescItem,
  SDescriptions,
  SEmpty,
  SHint,
  SSkeleton,
  SStatusBadge,
  type Tone
} from '@sub2api/ui'
import { HubAccountIssue } from '@subhub/plugin-ui'
import {
  automationOf,
  creditsSnapshotText,
  historyEntryMeta,
  policySourceText,
  setAccountAutomation,
  setAutomationDefaults,
  thresholdRuleText
} from './automation'
import {
  accountIssues,
  errorMessage,
  hubUi,
  localizeMessage,
  listResetCredits,
  redeemResetCredit,
  summarizeAutomation,
  useCodexHost,
  type AccountAutomationSummary,
  type ResetCredit,
  type ResetCredits,
  type ResetOutcome
} from './host'
import { allCredits, anyFull, availableCredits, unixMs, usageWindows, type QuotaLike } from './resetCredits'
import { setResetCount } from './resetCount'
import CodexSubscriptionCard from './CodexSubscriptionCard.vue'

const props = defineProps<{ account: { id: number; name?: string; quota?: QuotaLike | null } }>()
// The account changed on the server (a reset was spent): the host reloads it.
const emit = defineEmits<{ (e: 'changed'): void }>()
const host = useCodexHost()
const t = host.t
// POST /reset-credits/list and /consume act on the account (RouteAccounts
// update): without account:update at any scope both are refused, so the tab
// says so instead of failing to load.
const mayUpdate = computed(() => host.permissions.hasAction?.('account:update') === true)
const canUse = computed(() => mayUpdate.value && host.can('codex:reset'))
const canViewAutomation = computed(() => host.can('codex:view'))

/** Refusals that spent nothing: shown as a warning with the plugin's message. */
const REFUSALS = new Set(['nothing_to_reset', 'no_credit'])
/** Credit status tones; redeemed and unknown statuses are gray (an unknown one shows as sent). */
const STATUS_TONES: Record<string, Tone> = { available: 'success', redeeming: 'info' }
const statusLabels = computed(() => ({
  available: t('reset.status.available'),
  redeeming: t('reset.status.redeeming'),
  redeemed: t('reset.status.redeemed')
}))

const data = ref<ResetCredits | null>(null)
const autoData = ref<AccountAutomationSummary | null>(null)
/** The snapshot read after a reset refreshed it; null: the account's own. */
const freshQuota = ref<QuotaLike | null>(null)
/** Set once a reset cleared windows without a usage refresh: the snapshot is stale until the account's next request. */
const awaitingUsage = ref(false)
/** Why the usage could not be refreshed after the reset ('' = no reason given). */
const usageError = ref('')
const loading = ref(false)
// Raw failure: localized where it is shown, so it follows a language switch.
const error = ref<unknown>(null)
const errorText = computed(() => (error.value ? errorMessage(error.value, t('reset.loadFailed')) : ''))
/** The id of the credit being used, '' when idle. */
const busy = ref('')

const autoSummary = computed(() => autoData.value ?? automationOf(props.account.id) ?? null)
const historyItems = computed(() =>
  (autoSummary.value?.history ?? []).slice(0, 10).map((entry) => ({
    ...entry,
    meta: historyEntryMeta(t, entry)
  }))
)

const credits = computed(() => availableCredits(data.value))
const listed = computed(() => allCredits(data.value))
const count = computed(() => data.value?.available_count ?? 0)
const usage = computed(() => {
  const ws = usageWindows(freshQuota.value ?? props.account.quota)
  return awaitingUsage.value ? ws.map((w) => ({ ...w, full: false })) : ws
})
const full = computed(() => anyFull(usage.value))

async function loadAutomation() {
  if (!canViewAutomation.value) return
  const id = props.account.id
  try {
    const res = await summarizeAutomation([id], true)
    if (res?.defaults) setAutomationDefaults(res.defaults)
    const summary = res?.accounts?.[String(id)] ?? null
    if (summary) setAccountAutomation(id, summary)
    if (id === props.account.id) autoData.value = summary
  } catch {
    // Keep existing view silently when summary cache cannot be read.
  }
}

async function load() {
  if (!mayUpdate.value) return
  const id = props.account.id
  loading.value = true
  error.value = null
  try {
    const r = await listResetCredits(id)
    setResetCount(id, r.available_count)
    if (id === props.account.id) data.value = r
  } catch (e) {
    if (id === props.account.id) error.value = e
  } finally {
    if (id === props.account.id) loading.value = false
  }
}

function confirmText(c: ResetCredit) {
  const usageText = usage.value.map((w) => `${t(`reset.window${w.key}`)} ${w.percent ?? '?'}%`).join(' · ')
  const parts = [t('reset.confirm.body', { name: props.account.name || `#${props.account.id}`, title: c.title || t('reset.defaultTitle') })]
  if (usageText) parts.push(t('reset.confirm.usage', { usage: usageText }))
  if (!full.value) parts.push(t('reset.confirm.notFull'))
  parts.push(t('reset.confirm.final'))
  return parts.join('\n')
}

async function use(c: ResetCredit) {
  const id = props.account.id
  const ok = await host.confirm({ title: t('reset.confirm.title'), message: confirmText(c), confirmText: t('reset.use'), danger: true })
  if (!ok) return
  busy.value = c.id
  let spent = false
  try {
    const r = await redeemResetCredit(id, c.id)
    spent = true
    host.toast(r.account_restored ? t('reset.done', { n: r.windows_reset }) : t('reset.doneNotRestored'), r.account_restored ? 'success' : 'warning')
    await showUsage(id, r)
  } catch (e) {
    const refused = isApiError(e) && REFUSALS.has(e.code)
    host.toast(errorMessage(e, t('reset.failed')), refused ? 'warning' : 'error')
  } finally {
    busy.value = ''
  }
  await Promise.all([load(), loadAutomation()])
  // Only a consume that answered: a refusal or an error spent nothing.
  if (spent) emit('changed')
}

/** After a spent reset: the refreshed snapshot, or the usage marked as awaiting the next request. */
async function showUsage(id: number, r: ResetOutcome) {
  if (r.usage_refreshed) {
    try {
      const q = await host.api.get<QuotaLike>(`/accounts/${id}/quota`)
      if (id === props.account.id) {
        freshQuota.value = q
        awaitingUsage.value = false
      }
      return
    } catch {
      // Shown as awaiting below: the reset itself succeeded.
    }
  }
  if (id !== props.account.id) return
  usageError.value = r.usage_error || ''
  if (r.windows_reset > 0) awaitingUsage.value = true
}

// A newer quota from the parent (the list reloaded) replaces the one read after the reset.
watch(
  () => props.account.quota,
  () => {
    freshQuota.value = null
  }
)

watch(
  () => props.account.id,
  () => {
    data.value = null
    autoData.value = null
    freshQuota.value = null
    awaitingUsage.value = false
    usageError.value = ''
    void load()
    void loadAutomation()
  },
  { immediate: true }
)
</script>

<template>
  <div class="codex-reset" data-testid="codex-reset-tab">
    <HubAccountIssue :ui="hubUi" :issues="accountIssues" :account-id="account.id" :allowed="canViewAutomation" />
    <CodexSubscriptionCard :account-id="account.id" />

    <div v-if="canViewAutomation && autoSummary" class="codex-panel" data-testid="codex-automation-card">
      <div class="codex-row">
        <span class="codex-title">{{ t('automation.cardTitle') }}</span>
      </div>
      <SDescriptions dense label-width="9rem">
        <SDescItem :label="t('automation.autoResetTitle')">
          <span class="codex-auto-status" data-testid="codex-automation-reset-status">
            <SBadge size="xs" :tone="autoSummary.policy.effective_auto_reset ? 'success' : 'gray'">
              {{ autoSummary.policy.effective_auto_reset ? t('automation.statusEnabled') : t('automation.statusDisabled') }}
            </SBadge>
            <span v-if="autoSummary.policy.effective_auto_reset" class="codex-num">
              {{ t('automation.trigger7dRule', { rule: thresholdRuleText(t, autoSummary.policy.effective_threshold_dir, autoSummary.policy.effective_days) }) }}
            </span>
            <span class="codex-muted">({{ policySourceText(t, autoSummary.policy.auto_reset_mode) }})</span>
          </span>
        </SDescItem>
        <SDescItem :label="t('automation.autoCreditsTitle')">
          <span class="codex-auto-status" data-testid="codex-automation-credits-status">
            <SBadge size="xs" :tone="autoSummary.policy.effective_auto_credits ? 'info' : 'gray'">
              {{ autoSummary.policy.effective_auto_credits ? t('automation.creditsStatusAllowed') : t('automation.creditsStatusShielded') }}
            </SBadge>
            <span class="codex-muted">({{ policySourceText(t, autoSummary.policy.auto_credits_mode) }})</span>
          </span>
        </SDescItem>
        <SDescItem :label="t('automation.creditsSnapshotLabel')">
          <span class="codex-num" data-testid="codex-automation-credits-balance">{{ creditsSnapshotText(t, autoSummary.credits) }}</span>
        </SDescItem>
      </SDescriptions>
    </div>

    <div class="codex-reset-head">
      <div class="codex-reset-count">
        <span class="codex-reset-num codex-num" data-testid="codex-reset-count">{{ loading && !data ? '…' : count }}</span>
        <span class="codex-muted">{{ t('reset.available') }}</span>
      </div>
      <div class="codex-reset-usage">
        <span v-for="w in usage" :key="w.key" class="codex-reset-window">
          <span class="codex-muted">{{ t(`reset.window${w.key}`) }}</span>
          <SBadge size="xs" :tone="w.full ? 'danger' : 'gray'" class="codex-num">{{ w.percent ?? '?' }}%</SBadge>
          <span v-if="w.resetsAt" class="codex-muted">
            {{ t('reset.resetsAt') }} <SDateTime :value="w.resetsAt" mode="absolute" />
          </span>
        </span>
        <span v-if="!usage.length" class="codex-muted">{{ t('reset.noUsage') }}</span>
        <span v-else-if="awaitingUsage" class="codex-muted" data-testid="codex-reset-usage-awaiting">{{
          usageError ? t('reset.usageRefreshFailed', { error: localizeMessage(usageError) }) : t('reset.usageAwaiting')
        }}</span>
      </div>
      <SButton
        v-if="canUse"
        variant="primary"
        size="sm"
        icon="refresh"
        :loading="!!credits[0] && busy === credits[0].id"
        :disabled="!credits.length || !!busy"
        data-testid="codex-reset-use-next"
        @click="use(credits[0])"
        >{{ t('reset.useNext') }}</SButton
      >
    </div>
    <SHint size="xs">{{ t('reset.hint') }}</SHint>
    <SAlert v-if="full && count" tone="warning" dense>{{ t('reset.fullHint') }}</SAlert>
    <SAlert v-if="errorText" tone="danger" dense>{{ errorText }}</SAlert>
    <SAlert v-if="!mayUpdate" tone="info" dense data-testid="codex-reset-needs-update">{{ t('reset.needsUpdate') }}</SAlert>

    <SSkeleton v-if="loading && !data" :lines="3" height="2.5rem" />
    <SEmpty v-else-if="mayUpdate && !listed.length && !error" size="sm" icon="inbox" :title="t('reset.emptyTitle')" :text="t('reset.emptyText')" />
    <ul v-else-if="listed.length" class="codex-reset-list">
      <li
        v-for="c in listed"
        :key="c.id"
        class="codex-reset-item"
        :class="{ 'codex-reset-item--spent': c.status !== 'available' }"
        data-testid="codex-reset-credit"
        :data-status="c.status"
      >
        <div class="codex-grow">
          <div class="codex-reset-title">
            {{ c.title || t('reset.defaultTitle') }}
            <SStatusBadge :status="c.status" :labels="statusLabels" :tones="STATUS_TONES" size="xs" />
          </div>
          <div class="codex-muted codex-reset-desc">{{ c.description || t('reset.defaultDescription') }}</div>
          <div class="codex-muted codex-reset-meta">
            <span v-if="c.expires_at">{{ t('reset.expires') }} <SDateTime :value="unixMs(c.expires_at)" mode="absolute" /></span>
            <span v-else>{{ t('reset.noExpiry') }}</span>
            <span v-if="c.granted_at" class="codex-reset-sep">·</span>
            <span v-if="c.granted_at">{{ t('reset.granted') }} <SDateTime :value="unixMs(c.granted_at)" mode="absolute" date-only /></span>
          </div>
        </div>
        <SButton v-if="canUse && c.status === 'available'" size="sm" :loading="busy === c.id" :disabled="!!busy" @click="use(c)">{{ t('reset.use') }}</SButton>
      </li>
    </ul>

    <div v-if="canViewAutomation && autoSummary" class="codex-panel" data-testid="codex-auto-history">
      <div class="codex-between">
        <span class="codex-title">{{ t('automation.historyTitle') }}</span>
        <span class="codex-muted codex-reset-desc">{{ t('automation.historyHint') }}</span>
      </div>
      <div v-if="!historyItems.length" class="codex-muted codex-history-empty" data-testid="codex-auto-history-empty">
        {{ t('automation.historyEmpty') }}
      </div>
      <ul v-else class="codex-reset-list codex-history-list">
        <li
          v-for="(item, idx) in historyItems"
          :key="`${item.ts}-${item.kind}-${idx}`"
          class="codex-history-item"
          data-testid="codex-auto-history-item"
          :data-kind="item.kind"
        >
          <div class="codex-history-head">
            <SBadge size="xs" :tone="item.meta.tone">{{ item.meta.label }}</SBadge>
            <SDateTime :value="item.ts * 1000" mode="absolute" class="codex-muted codex-num codex-reset-desc" />
          </div>
          <div v-if="item.meta.summary" class="codex-muted codex-reset-meta codex-num">{{ item.meta.summary }}</div>
        </li>
      </ul>
    </div>
  </div>
</template>
