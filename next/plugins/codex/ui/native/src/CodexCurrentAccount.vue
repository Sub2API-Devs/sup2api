<script setup lang="ts">
// The authorization the edited account has, and the switch to authorize it again.
import { computed } from 'vue'
import { SBadge, SButton, SDescItem, SDescriptions, SHint } from '@sub2api/ui'
import CodexSubscriptionExpiry from './CodexSubscriptionExpiry.vue'
import { useCodexHost } from './host'
import { planLabel } from './subscription'
import type { CredentialSummary } from './summary'

const props = defineProps<{ account: CredentialSummary; reauthOpen: boolean }>()
const emit = defineEmits<{ (e: 'update:reauthOpen', open: boolean): void }>()
const { t, i18n } = useCodexHost()

const subscription = computed(() => ({
  plan: props.account.plan,
  active_until: props.account.activeUntil,
  ...(props.account.verifiedAt !== null ? { verified_at: props.account.verifiedAt } : {})
}))
</script>

<template>
  <div class="codex-panel" data-testid="codex-current">
    <div class="codex-row">
      <span class="codex-title">{{ t('current.title') }}</span>
      <SBadge v-if="account.plan" tone="accent" size="xs">{{ planLabel(t, account.plan) }}</SBadge>
    </div>
    <SDescriptions dense label-width="8rem">
      <SDescItem :label="t('current.email')" :value="account.email || t('current.unknown')" />
      <SDescItem :label="t('current.expires')">
        <template v-if="account.expiresAt">
          <span class="codex-num" data-testid="codex-current-expires">{{ i18n.formatDateTime(account.expiresAt) }}</span>
          <span v-if="account.expiresAt < Date.now()" class="codex-muted codex-ml">{{ t('current.expired') }}</span>
        </template>
        <span v-else class="codex-muted" data-testid="codex-current-expires">{{ t('current.managedAutoRefresh') }}</span>
      </SDescItem>
      <SDescItem :label="t('subscription.until')">
        <CodexSubscriptionExpiry :sub="subscription" />
      </SDescItem>
      <SDescItem v-if="account.accountId" :label="t('current.accountId')" :value="account.accountId" mono />
      <SDescItem v-if="account.remoteAccountId" :label="t('current.remoteAccountId')" :value="`#${account.remoteAccountId}`" mono />
    </SDescriptions>
    <div class="codex-row">
      <SButton v-if="!reauthOpen" size="sm" icon="refresh" data-testid="codex-reauth" @click="emit('update:reauthOpen', true)">
        {{ t('current.reauth') }}
      </SButton>
      <SButton v-else size="sm" variant="ghost" data-testid="codex-reauth-cancel" @click="emit('update:reauthOpen', false)">
        {{ t('current.cancelReauth') }}
      </SButton>
    </div>
    <SHint size="xs">{{ reauthOpen ? t('current.reauthHint') : t('current.kept') }}</SHint>
  </div>
</template>
