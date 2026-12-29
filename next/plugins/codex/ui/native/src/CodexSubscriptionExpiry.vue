<script setup lang="ts">
// The end of a snapshot's billing period for the detail views: the date
// (struck through once passed on a paid plan) and what it means (left,
// today / tomorrow, to verify, ended), or "—" until a token refresh brings one.
import { computed } from 'vue'
import { SBadge, SDateTime } from '@sub2api/ui'
import type { Subscription } from './host'
import { useCodexHost } from './host'
import { expiryOf, expiryText, expiryTone } from './subscription'

const props = defineProps<{ sub: Subscription | undefined }>()
const t = useCodexHost().t
const view = computed(() => expiryOf(props.sub))
const tone = computed(() => expiryTone(view.value.state))
const text = computed(() => {
  const s = view.value.state
  if (s === 'active') return t('subscription.activeDetail')
  if (s === 'unverified') return t('subscription.unverifiedDetail')
  return s === 'undated' || s === 'none' ? t('subscription.undatedDetail') : expiryText(t, view.value)
})
</script>

<template>
  <span class="codex-inline-badges" data-testid="codex-subscription-expiry" :data-state="view.state">
    <template v-if="view.state === 'ended'">{{ t('subscription.endedPrefix') }} <SDateTime :value="view.until" mode="absolute" /> {{ t('subscription.endedSuffix') }}</template>
    <template v-else-if="view.state === 'active'">
      <span class="codex-muted">{{ t('subscription.activePrefix') }}</span>
      <SDateTime :value="view.until" mode="absolute" class="codex-num" />
      <span class="codex-muted">· {{ text }}</span>
    </template>
    <template v-else>
      <SDateTime :value="view.until" mode="absolute" class="codex-num" :class="{ 'codex-strike': view.state === 'unverified' }" />
      <SBadge v-if="tone" size="xs" :tone="tone">{{ text }}</SBadge>
      <span v-else class="codex-muted">{{ text }}</span>
    </template>
  </span>
</template>
