<script setup lang="ts">
// The account just authorized in the form, not saved yet, and the verification Google asks of it.
import { SAlert, SButton, SCopyButton, SIcon, SLink } from '@sub2api/ui'
import { useAntigravityHost } from '../host'
import type { AccountViewData } from './authModel'

/** replaced: the account had credentials before. */
defineProps<{ view: AccountViewData; replaced: boolean }>()
const emit = defineEmits<{ (e: 'again'): void }>()
const { t } = useAntigravityHost()
</script>

<template>
  <div class="antigravity-stack">
    <SAlert
      tone="success"
      :title="replaced ? t('done.titleReauth') : t('done.title')"
      data-testid="antigravity-authorized"
    >
      <div class="antigravity-stack">
        <span v-if="view.email" class="antigravity-break" data-testid="antigravity-authorized-email">
          {{
            view.plan.shortText
              ? t('done.detail', { email: view.email, plan: view.plan.shortText })
              : view.email
          }}
        </span>
        <span v-else>{{ t('done.noEmail') }}</span>
        <span v-if="view.projectId" class="antigravity-sub antigravity-mono" data-testid="antigravity-authorized-project">
          {{ t('current.projectId') }}: {{ view.projectId }}
        </span>
        <span v-if="view.remoteId" class="antigravity-sub antigravity-num" data-testid="antigravity-authorized-remote-id">
          {{ t('current.remoteAccountId') }}: #{{ view.remoteId }}
        </span>
      </div>
      <template #actions>
        <SButton size="sm" variant="ghost" icon="refresh" data-testid="antigravity-again" @click="emit('again')">
          {{ t('done.again') }}
        </SButton>
      </template>
    </SAlert>

    <SAlert
      v-if="view.verifyUrl"
      tone="warning"
      dense
      :title="t('auth.verifyRequiredTitle')"
      data-testid="antigravity-auth-verify-notice"
    >
      <div class="antigravity-stack">
        <span>{{ t('auth.verifyRequiredHint') }}</span>
        <div class="antigravity-row">
          <SLink :href="view.verifyUrl" external class="antigravity-link" data-testid="antigravity-auth-verify-link">
            <SIcon name="external" class="antigravity-icon" />{{ t('issue.openVerifyUrl') }}
          </SLink>
          <SCopyButton :text="view.verifyUrl" :label="t('issue.copyUrl')" size="xs" variant="secondary" />
        </div>
      </div>
    </SAlert>
  </div>
</template>
