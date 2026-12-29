<script setup lang="ts">
// The hub account an edited account is bound to, and the switch to authorize it again.
import { SButton, SChip, SDescItem, SDescriptions, SHint } from '@sub2api/ui'
import { useAntigravityHost } from '../host'
import type { AccountViewData } from './authModel'

defineProps<{ view: AccountViewData; reauthOpen: boolean }>()
const emit = defineEmits<{ (e: 'update:reauthOpen', v: boolean): void }>()
const { t } = useAntigravityHost()
</script>

<template>
  <div class="antigravity-panel" data-testid="antigravity-current">
    <div class="antigravity-between">
      <span class="antigravity-title">{{ t('current.title') }}</span>
      <SChip v-if="view.plan.shortText" size="xs" :tone="view.plan.chipTone">
        {{ view.plan.shortText }}
      </SChip>
    </div>
    <SDescriptions dense label-width="8.5rem">
      <SDescItem :label="t('current.email')" :value="view.email || t('current.unknown')" />
      <SDescItem v-if="view.projectId" :label="t('current.projectId')" :value="view.projectId" mono />
      <SDescItem
        v-if="view.remoteId"
        :label="t('current.remoteAccountId')"
        :value="`#${view.remoteId}`"
        mono
      />
    </SDescriptions>
    <div class="antigravity-row">
      <SButton v-if="!reauthOpen" size="sm" icon="refresh" data-testid="antigravity-reauth" @click="emit('update:reauthOpen', true)">
        {{ t('current.reauth') }}
      </SButton>
      <SButton v-else size="sm" variant="ghost" data-testid="antigravity-reauth-cancel" @click="emit('update:reauthOpen', false)">
        {{ t('current.cancelReauth') }}
      </SButton>
    </div>
    <SHint size="xs">{{ reauthOpen ? t('current.reauthHint') : t('current.kept') }}</SHint>
  </div>
</template>
