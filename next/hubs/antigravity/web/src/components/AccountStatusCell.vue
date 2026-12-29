<script setup lang="ts">
import { computed } from 'vue'
import { formatDateTime } from '@subhub/web-kit'
import type { HubAccount } from '@/api/types'
import { localizeBilingualMessage, t } from '@/kit'
import { statusMeta } from '@/utils/format'
import ExternalLink from './ExternalLink.vue'
import FamilyGroupTag from './FamilyGroupTag.vue'

const props = defineProps<{ account: HubAccount }>()

const status = computed(() => statusMeta(props.account.status))
const isBanned = computed(() => Boolean(props.account.ban_code || props.account.appeal_url))
const details = computed(() => {
  const { status_reason: reason, last_error: error, last_error_at: at } = props.account
  return [
    reason && t('accounts.reason', { reason: localizeBilingualMessage(reason) }),
    error && t('accounts.lastError', { time: formatDateTime(at), error: localizeBilingualMessage(error) })
  ]
    .filter(Boolean)
    .join('\n')
})
</script>

<template>
  <div class="agh-status">
    <div class="agh-status-line">
      <el-tooltip :disabled="!details" :content="details" placement="top" popper-class="cxh-tooltip">
        <el-tag size="small" :type="status.type" data-testid="status-tag">{{ status.label }}</el-tag>
      </el-tooltip>
      <FamilyGroupTag v-if="account.family_group" :group="account.family_group" />
    </div>

    <div v-if="account.verify_url" class="agh-alert is-warning" data-testid="verify-box">
      <el-tag size="small" type="warning" effect="dark">{{ t('accounts.verifyTag') }}</el-tag>
      <ExternalLink :url="account.verify_url" :label="t('accounts.verifyBtn')" type="warning" />
    </div>

    <div v-if="isBanned" class="agh-alert is-danger" data-testid="ban-box">
      <el-tag size="small" type="danger" effect="dark">{{ t('accounts.bannedTag') }}</el-tag>
      <code v-if="account.ban_code" class="cxh-mono agh-ban-code">{{ account.ban_code }}</code>
      <ExternalLink v-if="account.appeal_url" :url="account.appeal_url" :label="t('accounts.appealBtn')" type="danger" />
    </div>

    <div class="agh-session">
      <span class="agh-dot" :class="{ 'is-online': account.session_active }" />
      {{ account.session_active ? t('accounts.sessionActive') : t('accounts.sessionIdle') }}
      · {{ t('accounts.requests', { count: account.total_requests }) }}
    </div>
    <div v-if="account.last_used_at" class="cxh-muted-text">
      {{ t('accounts.lastUsed', { time: formatDateTime(account.last_used_at) }) }}
    </div>
  </div>
</template>

<style scoped>
.agh-status { display: flex; flex-direction: column; gap: 4px; }
.agh-status-line { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; }
.agh-alert { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; padding: 5px 6px; border-radius: 6px; }
.agh-alert.is-warning { background: var(--cxh-stat-amber-bg); }
.agh-alert.is-danger { background: var(--cxh-danger-bg); }
.agh-ban-code { font-size: 11.5px; color: var(--cxh-danger-text); word-break: break-all; }
.agh-session { display: flex; align-items: center; gap: 5px; font-size: 12px; color: var(--cxh-text-secondary); }
.agh-dot { flex-shrink: 0; width: 7px; height: 7px; border-radius: 50%; background: var(--cxh-subtle); }
.agh-dot.is-online { background: var(--cxh-dot-online); box-shadow: 0 0 0 3px var(--cxh-dot-online-ring); }
</style>
