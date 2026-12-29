<script setup lang="ts">
// account.list.quota slot (both account types): the account's ChatGPT plan
// and how long its billing period has left, on one line beside the reset
// badge. Both come from the plugin's cached snapshot (subscription.ts), so
// the list's refreshes never reach OpenAI; the hover title has the plan's
// full name and the end's date.
import { computed, watch } from 'vue'
import { SBadge, SChip } from '@sub2api/ui'
import { useCodexHost } from './host'
import { expiryOf, expiryText, expiryTone, planTone, requestSubscription, shortPlanLabel, subscriptionAnswered, subscriptionOf, subscriptionTitle } from './subscription'

const props = defineProps<{ account: { id: number } }>()
const host = useCodexHost()
const t = host.t
// Nothing until the summary answers: a pending or failed request is not "unknown plan".
const ready = computed(() => subscriptionAnswered(props.account.id))
const sub = computed(() => subscriptionOf(props.account.id))
const view = computed(() => expiryOf(sub.value))
const label = computed(() => shortPlanLabel(t, sub.value?.plan))
const text = computed(() => expiryText(t, view.value))
const tone = computed(() => expiryTone(view.value.state))
const title = computed(() => subscriptionTitle(t, (v) => host.i18n.formatDateTime(v), sub.value, view.value))

// A list reload hands every row a new object: ask again then.
watch(
  () => props.account,
  (a) => requestSubscription(a.id),
  { immediate: true }
)
</script>

<template>
  <span v-if="ready" class="codex-inline-badges" :title="title" data-testid="codex-plan-badge" :data-state="view.state">
    <SChip v-if="label" size="xs" :tone="planTone(sub?.plan)" data-testid="codex-plan-name">{{ label }}</SChip>
    <SChip v-else size="xs" class="codex-plan-unknown" data-testid="codex-plan-name">{{ t('subscription.unknownPlan') }}</SChip>
    <SBadge v-if="text && tone" size="xs" :tone="tone" data-testid="codex-plan-expiry">{{ text }}</SBadge>
    <span v-else-if="text" class="codex-muted codex-num" data-testid="codex-plan-expiry">{{ text }}</span>
  </span>
</template>
