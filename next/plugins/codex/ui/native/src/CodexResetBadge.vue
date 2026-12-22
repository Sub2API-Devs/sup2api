<script setup lang="ts">
// account.list.quota slot (both account types): how many official usage
// resets the account has, beside its usage windows, plus compact auto-reset
// lightning marker and full-window Credits active / shield chip. Both counts
// and automation summaries come from the plugin's caches (resetCount.ts,
// automation.ts), so list refreshes never reach OpenAI. A click opens the
// detail tab's content (CodexResetTab) in a dialog.
import { computed, ref, watch } from 'vue'
import { SChip, SModal } from '@sub2api/ui'
import CodexResetTab from './CodexResetTab.vue'
import { automationOf, creditsBadgeView, requestAutomation, resetBadgeTitle } from './automation'
import { useCodexHost } from './host'
import { requestResetCount, resetCount } from './resetCount'
import { anyFull, usageWindows, type QuotaLike } from './resetCredits'

const props = defineProps<{ account: { id: number; name?: string; quota?: QuotaLike | null } }>()
const emit = defineEmits<{ (e: 'changed'): void }>()
const host = useCodexHost()
const t = host.t
const open = ref(false)
const count = computed(() => resetCount(props.account.id))
const autoSummary = computed(() => automationOf(props.account.id))
const autoResetOn = computed(() => autoSummary.value?.policy.effective_auto_reset === true)
const windowFull = computed(() => anyFull(usageWindows(props.account.quota)))
const creditsChip = computed(() => creditsBadgeView(t, windowFull.value, autoSummary.value?.policy, autoSummary.value?.credits))
const badgeTitle = computed(() =>
  resetBadgeTitle(t, (ms) => host.i18n.formatDateTime(ms), count.value, autoSummary.value)
)

// A list reload hands every row a new object: ask again then.
watch(
  () => props.account,
  (a) => {
    requestResetCount(a.id)
    if (host.can?.('codex:view') === true) requestAutomation(a.id)
  },
  { immediate: true }
)
</script>

<template>
  <template v-if="count !== undefined || creditsChip !== null">
    <SChip
      v-if="count !== undefined"
      clickable
      size="xs"
      :tone="count ? 'accent' : 'neutral'"
      :title="badgeTitle"
      data-testid="codex-reset-badge"
      :data-auto-reset="autoResetOn ? 'on' : undefined"
      @click="open = true"
      >{{ autoResetOn ? t('reset.badgeAuto', { n: count }) : t('reset.badge', { n: count }) }}</SChip
    >
    <SChip
      v-if="creditsChip"
      clickable
      size="xs"
      :tone="creditsChip.tone"
      :title="badgeTitle"
      data-testid="codex-credits-badge"
      @click="open = true"
      >{{ creditsChip.label }}</SChip
    >
    <SModal v-model:open="open" :title="t('reset.modalTitle', { name: account.name || `#${account.id}` })" width="lg">
      <CodexResetTab v-if="open" :account="account" @changed="emit('changed')" />
    </SModal>
  </template>
</template>
