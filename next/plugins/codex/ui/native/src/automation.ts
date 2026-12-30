import { ref } from 'vue'
import type { Tone } from '@sub2api/ui'
import {
  summarizeAutomation,
  type AccountAutomationPolicy,
  localizeMessage,
  type AccountAutomationSummary,
  type AutoHistoryEntry,
  type AutomationDefaults,
  type AutoMode,
  type CreditsSnapshot,
  type ThresholdDir
} from './host'
import { DEFAULT_AUTOMATION } from './settings'
import { createSummaryCache } from '@subhub/plugin-ui'

// Cached per-account automation summaries (POST /automation/summary) and pure
// policy resolution / formatting helpers shared by CodexAuthForm,
// CodexResetBadge and CodexResetTab.

type T = (key: string, params?: Record<string, unknown>) => string

const latestDefaults = ref<AutomationDefaults>({ ...DEFAULT_AUTOMATION })

const clampDays = (n: number) => Math.min(7, Math.max(0, n))

export function normalizeAutomationDefaults(raw?: Partial<AutomationDefaults> | null): AutomationDefaults {
  const days = typeof raw?.auto_reset_days === 'number' && Number.isFinite(raw.auto_reset_days) ? clampDays(raw.auto_reset_days) : DEFAULT_AUTOMATION.auto_reset_days
  return {
    auto_reset_enabled: Boolean(raw?.auto_reset_enabled),
    auto_reset_threshold_dir: raw?.auto_reset_threshold_dir === 'lte' ? 'lte' : 'gte',
    auto_reset_days: days,
    auto_credits_enabled: Boolean(raw?.auto_credits_enabled)
  }
}

export function setAutomationDefaults(d?: Partial<AutomationDefaults> | null) {
  if (!d || typeof d !== 'object') return
  latestDefaults.value = normalizeAutomationDefaults(d)
}

export const cachedAutomationDefaults = (): AutomationDefaults => ({ ...latestDefaults.value })

const summaries = createSummaryCache(async (ids) => {
  const res = await summarizeAutomation(ids, false)
  if (res?.defaults) setAutomationDefaults(res.defaults)
  return { accounts: res?.accounts ?? {} }
})

export const automationOf = (id: number) => summaries.get(id)
export const automationAnswered = (id: number) => summaries.answered(id)
export const requestAutomation = (id: number) => summaries.request(id)
export const setAccountAutomation = (id: number, summary: AccountAutomationSummary) => summaries.set(id, summary)

export const invalidateAutomation = (id: number) => summaries.invalidate(id)

/** Forgets every summary and the defaults. */
export function clearAutomation() {
  summaries.clear()
  latestDefaults.value = { ...DEFAULT_AUTOMATION }
}

function normalizeAutoMode(v: unknown): AutoMode {
  return v === 'on' || v === 'off' ? v : 'inherit'
}

function parseOptionalDays(v: unknown): number | null {
  if (v === undefined || v === null || v === '') return null
  if (typeof v === 'string' && v.trim() === '') return null
  const n = typeof v === 'number' ? v : Number(v)
  return Number.isFinite(n) ? clampDays(n) : null
}

/**
 * Pure client-side mirror of Go's ResolveAutoPolicy(global, acct) so
 * CodexAuthForm can preview the live effective policy before saving.
 */
export function resolveEffectivePolicy(
  model: Record<string, unknown> | null | undefined,
  defaults: Partial<AutomationDefaults> | null | undefined = DEFAULT_AUTOMATION
): AccountAutomationPolicy {
  const norm = normalizeAutomationDefaults(defaults)
  const resetMode = normalizeAutoMode(model?.auto_reset_mode)
  const creditsMode = normalizeAutoMode(model?.auto_credits_mode)
  const rawDir = model?.auto_reset_threshold_dir ?? model?.override_threshold_dir
  const overrideDir: ThresholdDir | '' = rawDir === 'gte' || rawDir === 'lte' ? rawDir : ''
  const rawDays = model && 'auto_reset_days' in model ? model.auto_reset_days : model?.override_days
  const overrideDays = parseOptionalDays(rawDays)

  const effectiveAutoReset = resetMode === 'on' ? true : resetMode === 'off' ? false : norm.auto_reset_enabled
  const effectiveDir: ThresholdDir = overrideDir || norm.auto_reset_threshold_dir
  const effectiveDays = overrideDays !== null ? overrideDays : norm.auto_reset_days
  const effectiveAutoCredits = creditsMode === 'on' ? true : creditsMode === 'off' ? false : norm.auto_credits_enabled

  return {
    auto_reset_mode: resetMode,
    override_threshold_dir: overrideDir,
    override_days: overrideDays,
    auto_credits_mode: creditsMode,
    effective_auto_reset: effectiveAutoReset,
    effective_threshold_dir: effectiveDir,
    effective_days: effectiveDays,
    effective_auto_credits: effectiveAutoCredits
  }
}

export function formatDays(days: number): string {
  if (!Number.isFinite(days)) return String(DEFAULT_AUTOMATION.auto_reset_days)
  return String(Number(days.toFixed(2)))
}

export function thresholdRuleText(t: T, dir: ThresholdDir, days: number): string {
  return t(dir === 'lte' ? 'automation.ruleLte' : 'automation.ruleGte', { days: formatDays(days) })
}

export function policySourceText(t: T, mode: AutoMode): string {
  return mode === 'on' || mode === 'off' ? t('automation.sourceOverride') : t('automation.sourceGlobal')
}

/** Live hint under the account form's auto-reset segmented toggle. */
export function autoResetFormHint(t: T, policy: AccountAutomationPolicy): string {
  const rule = thresholdRuleText(t, policy.effective_threshold_dir, policy.effective_days)
  if (policy.auto_reset_mode === 'on') return t('automation.resetHintOverrideOn', { rule })
  if (policy.auto_reset_mode === 'off') return t('automation.resetHintOverrideOff')
  return policy.effective_auto_reset ? t('automation.resetHintInheritOn', { rule }) : t('automation.resetHintInheritOff')
}

/** Live hint under the account form's auto-credits segmented toggle. */
export function autoCreditsFormHint(t: T, policy: AccountAutomationPolicy, credits?: CreditsSnapshot | null): string {
  let base: string
  if (policy.auto_credits_mode === 'on') base = t('automation.creditsHintOverrideOn')
  else if (policy.auto_credits_mode === 'off') base = t('automation.creditsHintOverrideOff')
  else base = policy.effective_auto_credits ? t('automation.creditsHintInheritOn') : t('automation.creditsHintInheritOff')
  if (!credits) return base
  return `${base} · ${t('automation.creditsSnapshotLabel')}: ${creditsSnapshotText(t, credits)}`
}

export function hasAvailableCredits(credits?: CreditsSnapshot | null): boolean {
  return Boolean(credits && (credits.unlimited || credits.has_credits))
}

export function creditsSnapshotText(t: T, credits?: CreditsSnapshot | null): string {
  if (!credits) return t('automation.creditsUnknown')
  if (credits.unlimited) return t('automation.creditsUnlimited')
  if (credits.has_credits) {
    const bal = credits.balance?.trim()
    return bal ? t('automation.creditsBalance', { balance: bal }) : t('automation.creditsAvailable')
  }
  return t('automation.creditsNone')
}

export interface CreditsBadgeView {
  tone: 'info' | 'neutral'
  label: string
}

/** Compact list chip shown beside the reset badge when at least one usage window is at 100%. */
export function creditsBadgeView(
  t: T,
  windowFull: boolean,
  policy: AccountAutomationPolicy | undefined,
  credits?: CreditsSnapshot | null
): CreditsBadgeView | null {
  if (!windowFull || !policy) return null
  if (policy.effective_auto_credits) {
    if (credits?.unlimited) return { tone: 'info', label: t('automation.badgeCreditsUnlimited') }
    const bal = credits?.balance?.trim()
    return {
      tone: 'info',
      label: bal ? t('automation.badgeCreditsBalance', { balance: bal }) : t('automation.badgeCreditsActive')
    }
  }
  if (hasAvailableCredits(credits)) {
    return { tone: 'neutral', label: t('automation.badgeCreditsShielded') }
  }
  return null
}

export interface HistoryEntryMeta {
  tone: Tone
  label: string
  summary: string
}

export function historyEntryMeta(t: T, entry: AutoHistoryEntry): HistoryEntryMeta {
  let tone: Tone = 'gray'
  let label = entry.kind
  switch (entry.kind) {
    case 'reset_ok':
      tone = 'success'
      label = t('automation.historyKindResetOk')
      break
    case 'reset_no_credit':
      tone = 'warning'
      label = t('automation.historyKindResetNoCredit')
      break
    case 'reset_nothing':
      tone = 'gray'
      label = t('automation.historyKindResetNothing')
      break
    case 'reset_failed':
      tone = 'danger'
      label = t('automation.historyKindResetFailed')
      break
    case 'credits_shielded':
      tone = 'info'
      label = t('automation.historyKindCreditsShielded')
      break
    case 'credits_active':
      tone = 'info'
      label = t('automation.historyKindCreditsActive')
      break
  }

  const parts: string[] = []
  if (typeof entry.windows_reset === 'number' && entry.windows_reset > 0) {
    parts.push(t('automation.historyWindows', { n: entry.windows_reset }))
  }
  if (typeof entry.remaining_days === 'number' && Number.isFinite(entry.remaining_days)) {
    parts.push(t('automation.historyRemainingDays', { days: formatDays(entry.remaining_days) }))
  }
  if (entry.credits_balance?.trim()) {
    parts.push(t('automation.historyCreditsBalance', { balance: entry.credits_balance.trim() }))
  }
  if (entry.detail?.trim()) {
    parts.push(localizeMessage(entry.detail.trim()))
  } else if (entry.outcome?.trim()) {
    parts.push(entry.outcome.trim())
  }

  return { tone, label, summary: parts.join(' · ') }
}

/** Multi-line hover tooltip for CodexResetBadge summarizing resets, effective policies, credits and last event. */
export function resetBadgeTitle(
  t: T,
  formatDateTime: (ms: number) => string,
  count: number | undefined,
  summary?: AccountAutomationSummary
): string {
  const lines: string[] = []
  if (count !== undefined) lines.push(t('reset.badgeTitle', { n: count }))
  if (!summary) return lines.join('\n')

  const { policy, credits, last_event: lastEvent } = summary
  const resetSource = policySourceText(t, policy.auto_reset_mode)
  if (policy.effective_auto_reset) {
    const rule = thresholdRuleText(t, policy.effective_threshold_dir, policy.effective_days)
    lines.push(t('automation.tooltipResetOn', { rule, source: resetSource }))
  } else {
    lines.push(t('automation.tooltipResetOff', { source: resetSource }))
  }

  const creditsStatus = policy.effective_auto_credits ? t('automation.creditsStatusAllowed') : t('automation.creditsStatusShielded')
  const creditsSource = policySourceText(t, policy.auto_credits_mode)
  lines.push(
    t('automation.tooltipCredits', {
      status: creditsStatus,
      source: creditsSource,
      credits: creditsSnapshotText(t, credits)
    })
  )

  if (lastEvent && typeof lastEvent.ts === 'number' && lastEvent.ts > 0) {
    const meta = historyEntryMeta(t, lastEvent)
    lines.push(
      t('automation.tooltipLastEvent', {
        time: formatDateTime(lastEvent.ts * 1000),
        label: meta.label,
        summary: meta.summary ? ` (${meta.summary})` : ''
      })
    )
  }

  return lines.join('\n')
}
