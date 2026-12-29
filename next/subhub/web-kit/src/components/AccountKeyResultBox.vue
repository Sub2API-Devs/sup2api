<script setup lang="ts">
import { CircleCheckFilled, CopyDocument } from '@element-plus/icons-vue'
import { computed } from 'vue'
import { useHubKit } from '../kit'
import { titleCase } from '../utils/format'

const props = withDefaults(
  defineProps<{
    title?: string
    account?: { email?: string; plan_type?: string } | null
    accountApiKey: string
    isReauth?: boolean
    /** The Hub's own label and tag colour of the plan. */
    planLabel?: string
    planTag?: 'primary' | 'success' | 'warning' | 'danger' | 'info'
  }>(),
  { title: '', account: null, planLabel: '', planTag: 'info' }
)

const { keyPrefixes, keyTools, preferences } = useHubKit()
const { t } = preferences
const plan = computed(() => props.planLabel || titleCase(props.account?.plan_type ?? ''))
</script>

<template>
  <div class="cxh-key-result">
    <div class="cxh-key-header">
      <el-icon class="cxh-key-icon" :size="22"><CircleCheckFilled /></el-icon>
      <div>
        <div class="cxh-key-title">
          {{ title || (isReauth ? t('accountKey.resultReauthTitle') : t('accountKey.resultCreateTitle')) }}
        </div>
        <div v-if="account?.email || plan" class="cxh-key-meta">
          <span v-if="account?.email" class="cxh-mono">{{ account.email }}</span>
          <el-tag v-if="plan" size="small" :type="planTag" effect="light">
            {{ plan }}
          </el-tag>
        </div>
      </div>
    </div>

    <div v-if="accountApiKey" class="cxh-key-box">
      <div class="cxh-key-label">{{ t('accountKey.accountKeyBoxLabel') }}</div>
      <div class="cxh-key-row">
        <code class="cxh-mono cxh-key-value">{{ accountApiKey }}</code>
        <el-button
          type="primary"
          :icon="CopyDocument"
          @click="keyTools.copyToClipboard(accountApiKey, t('accountKey.copyAccountKeyToastLabel'))"
        >
          {{ t('accountKey.copyAccountKeyBtn') }}
        </el-button>
      </div>
      <div class="cxh-key-tip">
        {{ t('accountKey.accountKeyTipPrefix') }}<code>{{ keyPrefixes.account }}...</code>{{ t('accountKey.accountKeyTipMid') }}<code>sup2api</code>{{ t('accountKey.accountKeyTipSuffix') }}
      </div>
    </div>
  </div>
</template>

<style scoped>
.cxh-key-result {
  padding: 16px;
  border-radius: 10px;
  background: var(--cxh-success-bg);
  border: 1px solid var(--cxh-success-border);
}

.cxh-key-header {
  display: flex;
  align-items: center;
  gap: 10px;
}

.cxh-key-icon {
  color: var(--cxh-success-text);
  flex-shrink: 0;
}

.cxh-key-title {
  font-size: 15px;
  font-weight: 600;
  color: var(--cxh-success-strong);
}

.cxh-key-meta {
  margin-top: 4px;
  display: flex;
  align-items: center;
  gap: 8px;
  font-size: 13px;
  color: var(--cxh-success-text);
}

.cxh-key-box {
  margin-top: 14px;
  padding: 12px 14px;
  border-radius: 8px;
  background: var(--cxh-surface);
  border: 1px solid var(--cxh-success-border);
}

.cxh-key-label {
  font-size: 12px;
  font-weight: 600;
  color: var(--cxh-text-secondary);
  margin-bottom: 8px;
}

.cxh-key-row {
  display: flex;
  align-items: center;
  gap: 10px;
}

.cxh-key-value {
  flex: 1;
  padding: 8px 10px;
  background: var(--cxh-code-bg);
  border: 1px solid var(--cxh-code-border);
  border-radius: 6px;
  font-size: 13px;
  color: var(--cxh-text);
  word-break: break-all;
  user-select: all;
}

.cxh-key-tip {
  margin-top: 8px;
  font-size: 12px;
  color: var(--cxh-muted);
  line-height: 1.5;
}
</style>
