<script setup lang="ts">
import { CircleCheckFilled, CopyDocument } from '@element-plus/icons-vue'
import type { GptAccount } from '@/api/types'
import { copyToClipboard, formatPlanLabel, planTagType } from '@/utils/format'

defineProps<{
  title?: string
  account?: GptAccount | null
  accountApiKey: string
  isReauth?: boolean
}>()
</script>

<template>
  <div class="cxh-key-result">
    <div class="cxh-key-header">
      <el-icon class="cxh-key-icon" :size="22"><CircleCheckFilled /></el-icon>
      <div>
        <div class="cxh-key-title">
          {{ title || (isReauth ? '账号重新授权成功（单号 API Key 保持不变）' : '账号授权并入库成功') }}
        </div>
        <div v-if="account?.email || account?.plan_type" class="cxh-key-meta">
          <span v-if="account?.email" class="cxh-mono">{{ account.email }}</span>
          <el-tag
            v-if="account?.plan_type"
            size="small"
            :type="planTagType(account.plan_type)"
            effect="light"
          >
            {{ formatPlanLabel(account.plan_type) }}
          </el-tag>
        </div>
      </div>
    </div>

    <div v-if="accountApiKey" class="cxh-key-box">
      <div class="cxh-key-label">单账号调用 API Key（绑定 sup2api 账号使用）</div>
      <div class="cxh-key-row">
        <code class="cxh-mono cxh-key-value">{{ accountApiKey }}</code>
        <el-button
          type="primary"
          :icon="CopyDocument"
          @click="copyToClipboard(accountApiKey, '单号 API Key')"
        >
          复制单号 Key
        </el-button>
      </div>
      <div class="cxh-key-tip">
        请复制上方 <code>cxh_ak_...</code> 密钥并粘贴至 <code>sup2api</code> Codex 账号凭证。真实 OAuth Token 与住宅代理仅加密保存在 Codex Hub。
      </div>
    </div>
  </div>
</template>

<style scoped>
.cxh-key-result {
  padding: 16px;
  border-radius: 10px;
  background: #f0fdf4;
  border: 1px solid #bbf7d0;
}

.cxh-key-header {
  display: flex;
  align-items: center;
  gap: 10px;
}

.cxh-key-icon {
  color: #16a34a;
  flex-shrink: 0;
}

.cxh-key-title {
  font-size: 15px;
  font-weight: 600;
  color: #14532d;
}

.cxh-key-meta {
  margin-top: 4px;
  display: flex;
  align-items: center;
  gap: 8px;
  font-size: 13px;
  color: #166534;
}

.cxh-key-box {
  margin-top: 14px;
  padding: 12px 14px;
  border-radius: 8px;
  background: #ffffff;
  border: 1px solid #dcfce7;
}

.cxh-key-label {
  font-size: 12px;
  font-weight: 600;
  color: #475569;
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
  background: #f8fafc;
  border: 1px solid #e2e8f0;
  border-radius: 6px;
  font-size: 13px;
  color: #0f172a;
  word-break: break-all;
  user-select: all;
}

.cxh-key-tip {
  margin-top: 8px;
  font-size: 12px;
  color: #64748b;
  line-height: 1.5;
}
</style>
