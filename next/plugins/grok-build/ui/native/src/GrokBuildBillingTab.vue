<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { SAlert, SButton, SDescItem, SDescriptions } from '@sub2api/ui'
import { isApiError } from '@sub2api/host'
import { HubAccountIssue, useLatest } from '@subhub/plugin-ui'
import { accountIssues, errorMessage, hubUi, probeBilling, useGrokBuildHost, type BillingProbeResponse } from './host'

const props = defineProps<{ account: { id: number } }>()
const host = useGrokBuildHost()
const t = host.t

const busy = ref(false)
// Raw failure: localized where it is shown, so it follows a language switch.
const failure = ref<unknown>(null)
const data = ref<BillingProbeResponse | null>(null)

/** What to do first when the account cannot be asked about its billing yet. */
const setupHint = computed(() => {
  if (!isApiError(failure.value)) return ''
  if (failure.value.code === 'account_not_migrated') return t('billing.notMigrated')
  return failure.value.code === 'hub_not_configured' ? t('billing.notConnected') : ''
})

/** Grok Hub leaves the status out when it did not ask xAI. */
function isFine(code: number | undefined): boolean {
  return code === undefined || (code >= 200 && code < 300)
}

const upstreamStatusAlert = computed(() => {
  if (!data.value) return null
  const wOk = isFine(data.value.weekly_status_code)
  const mOk = isFine(data.value.monthly_status_code)
  if (wOk && mOk) return null
  return {
    tone: (!wOk && !mOk ? 'danger' : 'warning') as 'danger' | 'warning',
    message: t('billing.upstreamFailed', {
      weekly: data.value.weekly_status_code ?? '-',
      monthly: data.value.monthly_status_code ?? '-',
    }),
  }
})

const formatTime = (raw: string | undefined): string => (raw ? host.i18n.formatDateTime(raw) : '-')

const latest = useLatest()

// The tab stays open while another account is picked: nothing of the previous one may show.
watch(
  () => props.account.id,
  () => {
    latest.cancel()
    busy.value = false
    failure.value = null
    data.value = null
  },
  { flush: 'sync' }
)

async function onProbe() {
  const current = latest.next()
  busy.value = true
  failure.value = null
  try {
    const answer = await probeBilling(props.account.id)
    if (current()) data.value = answer
  } catch (err: unknown) {
    if (current()) failure.value = err
  } finally {
    if (current()) busy.value = false
  }
}
</script>

<template>
  <div class="grok-build-stack" data-testid="grok-build-billing-tab">
    <HubAccountIssue :ui="hubUi" :issues="accountIssues" :account-id="account.id" :allowed="host.can('grok_build:view')" />
    <div class="grok-build-row">
      <SButton type="button" :loading="busy" data-testid="grok-build-billing-probe" @click="onProbe">
        {{ t('billing.probe') }}
      </SButton>
    </div>

    <SAlert tone="info" dense data-testid="grok-build-billing-limit-hint">{{ t('billing.limitHint') }}</SAlert>

    <SAlert v-if="setupHint" tone="warning" data-testid="grok-build-billing-setup">{{ setupHint }}</SAlert>
    <SAlert v-else-if="failure" tone="danger" data-testid="grok-build-billing-error">{{ errorMessage(failure, t('actionFailed')) }}</SAlert>

    <SAlert
      v-if="upstreamStatusAlert"
      :tone="upstreamStatusAlert.tone"
      dense
      data-testid="grok-build-billing-status-alert"
    >
      {{ upstreamStatusAlert.message }}
    </SAlert>

    <SDescriptions v-if="data">
      <SDescItem :label="t('billing.plan')">{{ data.plan || t('billing.unknown') }}</SDescItem>
      <SDescItem v-if="data.usage_percent !== undefined" :label="t('billing.weeklyUsage')">
        {{ host.i18n.formatNumber(data.usage_percent, 1) }}%
      </SDescItem>
      <SDescItem
        v-if="data.used_cents !== undefined && data.monthly_limit_cents !== undefined"
        :label="t('billing.monthlyUsed')"
      >
        {{ host.i18n.formatMoney(data.used_cents / 100, 2) }} / {{ host.i18n.formatMoney(data.monthly_limit_cents / 100, 2) }}
      </SDescItem>
      <SDescItem v-if="data.prepaid_balance_cents !== undefined" :label="t('billing.prepaid')">
        {{ host.i18n.formatMoney(data.prepaid_balance_cents / 100, 2) }}
      </SDescItem>
      <SDescItem v-if="data.period_start || data.period_end" :label="t('billing.period')">
        {{ formatTime(data.period_start) }} ~ {{ formatTime(data.period_end) }}
      </SDescItem>
    </SDescriptions>
  </div>
</template>
