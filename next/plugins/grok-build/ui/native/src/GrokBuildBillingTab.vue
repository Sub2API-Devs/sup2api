<script setup lang="ts">
import { computed, ref } from 'vue'
import { SAlert, SButton, SDescItem, SDescriptions } from '@sub2api/ui'
import { formatError, probeBilling, useGrokBuildHost, type BillingProbeResponse } from './host'

const props = defineProps<{ account: { id: number } }>()
const host = useGrokBuildHost()
const t = host.t

const busy = ref(false)
const errorMsg = ref('')
const data = ref<BillingProbeResponse | null>(null)

function is2xx(code: number | undefined): boolean {
  return typeof code === 'number' && code >= 200 && code < 300
}

const upstreamStatusAlert = computed(() => {
  if (!data.value) return null
  const wOk = is2xx(data.value.weekly_status_code)
  const mOk = is2xx(data.value.monthly_status_code)
  if (wOk && mOk) return null
  return {
    tone: (!wOk && !mOk ? 'danger' : 'warning') as 'danger' | 'warning',
    message: t('billing.upstreamFailed', {
      weekly: data.value.weekly_status_code,
      monthly: data.value.monthly_status_code,
    }),
  }
})

async function onProbe() {
  busy.value = true
  errorMsg.value = ''
  try {
    data.value = await probeBilling(props.account.id)
  } catch (err: unknown) {
    errorMsg.value = formatError(err, t('auth.actionFailed'))
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <div class="grok-build-stack" data-testid="grok-build-billing-tab">
    <div class="grok-build-row">
      <SButton type="button" :loading="busy" data-testid="grok-build-billing-probe" @click="onProbe">
        {{ t('billing.probe') }}
      </SButton>
    </div>

    <SAlert tone="info" dense data-testid="grok-build-billing-limit-hint">{{ t('billing.limitHint') }}</SAlert>

    <SAlert v-if="errorMsg" tone="danger">{{ errorMsg }}</SAlert>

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
      <SDescItem v-if="data.prepaid_balance !== undefined" :label="t('billing.prepaid')">
        {{ host.i18n.formatMoney(data.prepaid_balance, 2) }}
      </SDescItem>
      <SDescItem v-if="data.period_start || data.period_end" :label="t('billing.period')">
        {{ data.period_start || '-' }} ~ {{ data.period_end || '-' }}
      </SDescItem>
    </SDescriptions>
  </div>
</template>
