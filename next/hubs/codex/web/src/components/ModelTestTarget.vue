<script setup lang="ts">
import type { GptAccount } from '@/api/types'
import { t } from '@/kit'
import { formatAccountLabel, formatPlanLabel, formatStatusMeta, planTagType } from '@/utils/format'
import { activeAccountIds } from '@/utils/models'
import { summarizeClientIdentity } from '@/utils/presets'

/** Which accounts a model test runs on: the given one, or a choice of the page's. */
defineProps<{
  account: GptAccount | null
  accounts: GptAccount[]
  /** How many accounts are tested side by side. */
  concurrency: number
  disabled?: boolean
}>()
const selectedIds = defineModel<number[]>('selectedIds', { required: true })

function formatAccountOptionLabel(acc: GptAccount): string {
  const plan = formatPlanLabel(acc.plan_type)
  const status = formatStatusMeta(acc.status).label
  return `#${acc.id} ${formatAccountLabel(acc)} (${plan} · ${status})`
}
</script>

<template>
  <div v-if="account" class="cxh-account-banner" data-testid="single-account-banner">
    <div class="cxh-banner-primary">
      <span class="cxh-mono cxh-banner-id">#{{ account.id }}</span>
      <span class="cxh-banner-email">
        {{ formatAccountLabel(account) }}
      </span>
      <el-tag size="small" :type="planTagType(account.plan_type)" effect="light">
        {{ formatPlanLabel(account.plan_type) }}
      </el-tag>
      <el-tag size="small" :type="formatStatusMeta(account.status).type">
        {{ formatStatusMeta(account.status).label }}
      </el-tag>
    </div>
    <div class="cxh-banner-meta">
      <span>
        {{ t('modelTest.proxyPrefix') }}<code class="cxh-mono">{{ account.proxy_display || t('common.direct') }}</code>
      </span>
      <span class="cxh-sep"> · </span>
      <span>
        {{ t('modelTest.identityPrefix') }}<strong>{{
          summarizeClientIdentity(account.originator, account.user_agent).badge
        }}</strong>
      </span>
    </div>
  </div>

  <div v-else class="cxh-batch-accounts-box" data-testid="batch-accounts-box">
    <div class="cxh-batch-header">
      <span class="cxh-field-title">
        {{
          t('modelTest.batchTargetTitle', {
            selected: selectedIds.length,
            total: accounts.length,
            concurrency: concurrency
          })
        }}
      </span>
      <div class="cxh-batch-quick-btns">
        <el-button
          size="small"
          link
          type="primary"
          :disabled="disabled"
          data-testid="btn-select-all-accounts"
          @click="selectedIds = accounts.map((acc) => acc.id)"
        >
          {{ t('modelTest.selectAllPage') }}
        </el-button>
        <el-button
          size="small"
          link
          type="primary"
          :disabled="disabled"
          data-testid="btn-select-active-accounts"
          @click="selectedIds = activeAccountIds(accounts)"
        >
          {{ t('modelTest.selectActiveOnly') }}
        </el-button>
        <el-button
          size="small"
          link
          type="info"
          :disabled="disabled"
          data-testid="btn-clear-accounts"
          @click="selectedIds = []"
        >
          {{ t('common.clear') }}
        </el-button>
      </div>
    </div>

    <el-select
      v-model="selectedIds"
      multiple
      filterable
      collapse-tags
      collapse-tags-tooltip
      :max-collapse-tags="4"
      :disabled="disabled"
      :placeholder="t('modelTest.selectPlaceholder')"
      style="width: 100%"
      data-testid="batch-account-select"
    >
      <el-option
        v-for="acc in accounts"
        :key="acc.id"
        :value="acc.id"
        :label="formatAccountOptionLabel(acc)"
      />
    </el-select>
  </div>
</template>

<style scoped>
.cxh-account-banner,
.cxh-batch-accounts-box {
  padding: 10px 14px;
  border-radius: 8px;
  background: var(--cxh-surface-soft);
  border: 1px solid var(--cxh-border);
  margin-bottom: 14px;
}

.cxh-banner-primary {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}

.cxh-banner-id {
  font-size: 12.5px;
  color: var(--cxh-muted);
}

.cxh-banner-email {
  font-weight: 600;
  color: var(--cxh-text);
  font-size: 13.5px;
}

.cxh-banner-meta {
  margin-top: 6px;
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
  font-size: 12px;
  color: var(--cxh-text-secondary);
}

.cxh-batch-header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  flex-wrap: wrap;
  margin-bottom: 8px;
}

.cxh-field-title {
  font-size: 12.5px;
  font-weight: 600;
  color: var(--cxh-text-secondary);
}

.cxh-batch-quick-btns {
  display: flex;
  align-items: center;
  gap: 6px;
}

.cxh-sep {
  color: var(--cxh-subtle);
}
</style>
