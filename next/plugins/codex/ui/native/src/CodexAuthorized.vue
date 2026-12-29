<script setup lang="ts">
// The account just authorized in the form, not saved yet.
import { SAlert, SButton } from '@sub2api/ui'
import { useCodexHost } from './host'
import { planLabel } from './subscription'
import type { CredentialSummary } from './summary'

/** replaced: the account had credentials before. */
defineProps<{ account: CredentialSummary; replaced: boolean }>()
const emit = defineEmits<{ (e: 'again'): void }>()
const { t, i18n } = useCodexHost()
</script>

<template>
  <SAlert tone="success" :title="replaced ? t('done.titleReauth') : t('done.title')" data-testid="codex-authorized">
    <span v-if="account.email" class="codex-break" data-testid="codex-authorized-email">{{
      account.plan ? t('done.detail', { email: account.email, plan: planLabel(t, account.plan) }) : account.email
    }}</span>
    <span v-else>{{ t('done.noEmail') }}</span>
    <span v-if="account.expiresAt" class="codex-sub codex-num">
      {{ t('current.expires') }}: {{ i18n.formatDateTime(account.expiresAt) }}
    </span>
    <span v-if="account.remoteAccountId" class="codex-sub codex-num" data-testid="codex-authorized-remote-id">
      {{ t('current.remoteAccountId') }}: #{{ account.remoteAccountId }}
    </span>
    <template #actions>
      <SButton size="sm" variant="ghost" icon="refresh" data-testid="codex-again" @click="emit('again')">{{ t('done.again') }}</SButton>
    </template>
  </SAlert>
</template>
