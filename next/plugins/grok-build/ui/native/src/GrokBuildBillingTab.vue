<script setup lang="ts">
import { ref } from 'vue'
import { SAlert, SButton, SDescItem, SDescriptions } from '@sub2api/ui'
import { probeBilling, useGrokBuildHost, type BillingProbeResponse } from './host'

const props = defineProps<{ account: { id: number } }>()
const host = useGrokBuildHost()
const t = host.t

const busy = ref(false)
const errorMsg = ref('')
const data = ref<BillingProbeResponse | null>(null)

async function onProbe() {
  busy.value = true
  errorMsg.value = ''
  try {
    data.value = await probeBilling(props.account.id)
  } catch (err: unknown) {
    errorMsg.value = err instanceof Error ? err.message : String(err)
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <div class="grok-build-stack" data-testid="grok-build-billing-tab">
    <div class="grok-build-row">
      <SButton type="button" :loading="busy" @click="onProbe">
        {{ t('billing.probe') }}
      </SButton>
    </div>
    <SAlert v-if="errorMsg" tone="danger">{{ errorMsg }}</SAlert>
    <SDescriptions v-if="data">
      <SDescItem :label="t('billing.plan')">{{ data.plan || t('billing.unknown') }}</SDescItem>
      <SDescItem v-if="data.usage_percent !== undefined" :label="t('billing.weeklyUsage')">
        {{ data.usage_percent.toFixed(1) }}%
      </SDescItem>
      <SDescItem
        v-if="data.used_cents !== undefined && data.monthly_limit_cents !== undefined"
        :label="t('billing.monthlyUsed')"
      >
        ${{ (data.used_cents / 100).toFixed(2) }} / ${{ (data.monthly_limit_cents / 100).toFixed(2) }}
      </SDescItem>
      <SDescItem v-if="data.prepaid_balance !== undefined" :label="t('billing.prepaid')">
        ${{ data.prepaid_balance.toFixed(2) }}
      </SDescItem>
      <SDescItem v-if="data.period_start || data.period_end" :label="t('billing.period')">
        {{ data.period_start || '-' }} ~ {{ data.period_end || '-' }}
      </SDescItem>
    </SDescriptions>
  </div>
</template>
