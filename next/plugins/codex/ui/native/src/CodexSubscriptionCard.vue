<script setup lang="ts">
// Top of the codex detail tab (CodexResetTab): the account's ChatGPT plan
// and the end of its billing period, from the plugin's cached snapshot
// (subscription.ts; no request to OpenAI). Hidden without codex:view.
import { computed, watch } from 'vue'
import { SChip, SDescItem, SDescriptions, SHint } from '@sub2api/ui'
import CodexSubscriptionExpiry from './CodexSubscriptionExpiry.vue'
import { useCodexHost } from './host'
import { planLabel, planTone, requestSubscription, subscriptionAnswered, subscriptionOf } from './subscription'

const props = defineProps<{ accountId: number }>()
const host = useCodexHost()
const t = host.t
const allowed = computed(() => host.can('codex:view'))
const ready = computed(() => subscriptionAnswered(props.accountId))
const sub = computed(() => subscriptionOf(props.accountId))
const label = computed(() => planLabel(t, sub.value?.plan))

watch(
  () => props.accountId,
  (id) => {
    if (allowed.value) requestSubscription(id)
  },
  { immediate: true }
)
</script>

<template>
  <div v-if="allowed" class="codex-panel" data-testid="codex-subscription-card">
    <div class="codex-row">
      <span class="codex-title">{{ t('subscription.title') }}</span>
    </div>
    <SDescriptions dense label-width="8rem">
      <SDescItem :label="t('subscription.plan')">
        <SChip v-if="label" size="xs" :tone="planTone(sub?.plan)">{{ label }}</SChip>
        <SChip v-else-if="ready" size="xs" class="codex-plan-unknown">{{ t('subscription.unknownPlan') }}</SChip>
      </SDescItem>
      <SDescItem :label="t('subscription.until')">
        <CodexSubscriptionExpiry v-if="ready" :sub="sub" />
      </SDescItem>
    </SDescriptions>
    <SHint size="xs">{{ t('subscription.hint') }}</SHint>
  </div>
</template>
