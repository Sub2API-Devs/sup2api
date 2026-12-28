<script setup lang="ts">
import { ArrowDown, CopyDocument, Key, RefreshRight } from '@element-plus/icons-vue'
import type { GptAccount } from '@/api/types'
import {
  copyToClipboard,
  formatAuthType,
  formatPlanLabel,
  formatStatusMeta,
  formatSubscriptionExpiry,
  maskApiKey,
  planTagType
} from '@/utils/format'
import { summarizeClientIdentity } from '@/utils/presets'
import AccountQuotaCell from './AccountQuotaCell.vue'

defineProps<{
  accounts: GptAccount[]
  loading?: boolean
  busyMap: Record<string, boolean>
  readonly?: boolean
}>()

const emit = defineEmits<{
  (e: 'test', row: GptAccount): void
  (e: 'test-model', row: GptAccount): void
  (e: 'refresh-usage', row: GptAccount): void
  (e: 'reauth', row: GptAccount): void
  (e: 'rotate-key', row: GptAccount): void
  (e: 'consume-reset', row: GptAccount): void
  (e: 'edit', row: GptAccount): void
  (e: 'delete', row: GptAccount): void
}>()

const asAcc = (row: unknown): GptAccount => row as GptAccount

function statusTooltip(row: unknown): string {
  const acc = asAcc(row)
  const parts: string[] = []
  if (acc.status_reason) parts.push(`原因: ${acc.status_reason}`)
  if (acc.last_error) parts.push(`最近错误: ${acc.last_error}`)
  return parts.join('\n')
}

function handleMoreCommand(cmd: string, row: unknown) {
  const acc = asAcc(row)
  if (cmd === 'quick-test') emit('test', acc)
  else if (cmd === 'reset') emit('consume-reset', acc)
  else if (cmd === 'edit') emit('edit', acc)
  else if (cmd === 'delete') emit('delete', acc)
}
</script>

<template>
  <el-table
    v-loading="loading"
    :data="accounts"
    row-key="id"
    stripe
    class="cxh-accounts-table"
    empty-text="暂无 GPT 账号，点击右上角「+ 新建 / 授权账号」接入"
  >
    <el-table-column label="账号 / 邮箱" min-width="215">
      <template #default="{ row }">
        <div class="cxh-cell-main">
          <span class="cxh-id-tag cxh-mono">#{{ asAcc(row).id }}</span>
          <span class="cxh-acc-name">{{ asAcc(row).name || asAcc(row).email || '未命名账号' }}</span>
          <el-tag size="small" :type="formatAuthType(asAcc(row).auth_type).type" effect="plain">
            {{ formatAuthType(asAcc(row).auth_type).label }}
          </el-tag>
        </div>
        <div class="cxh-cell-sub cxh-mono">{{ asAcc(row).email || asAcc(row).chatgpt_account_id || '—' }}</div>
      </template>
    </el-table-column>

    <el-table-column label="订阅套餐" min-width="155">
      <template #default="{ row }">
        <div class="cxh-cell-main">
          <el-tag size="small" :type="planTagType(asAcc(row).plan_type)" effect="light">
            {{ formatPlanLabel(asAcc(row).plan_type) }}
          </el-tag>
          <el-tag
            size="small"
            :type="asAcc(row).reset_credits_available > 0 ? 'success' : 'info'"
            effect="plain"
          >
            重置卡 x{{ asAcc(row).reset_credits_available }}
          </el-tag>
        </div>
        <div
          v-if="formatSubscriptionExpiry(asAcc(row).subscription_active_until).text"
          class="cxh-cell-sub"
          :class="{ 'is-warn': formatSubscriptionExpiry(asAcc(row).subscription_active_until).tone === 'soon' }"
        >
          {{ formatSubscriptionExpiry(asAcc(row).subscription_active_until).text }}
        </div>
      </template>
    </el-table-column>

    <el-table-column label="状态与遥测" min-width="165">
      <template #default="{ row }">
        <div class="cxh-cell-main">
          <el-tooltip :disabled="!statusTooltip(row)" :content="statusTooltip(row)" placement="top">
            <el-tag size="small" :type="formatStatusMeta(asAcc(row).status).type">
              {{ formatStatusMeta(asAcc(row).status).label }}
            </el-tag>
          </el-tooltip>
        </div>
        <div class="cxh-telemetry-line">
          <span class="cxh-dot" :class="asAcc(row).telemetry_online ? 'is-online' : 'is-idle'" />
          <span v-if="asAcc(row).telemetry_online" class="cxh-telemetry-online">
            遥测在线 · 会话 {{ asAcc(row).telemetry_sessions }}
          </span>
          <span v-else class="cxh-muted-text">空闲休眠</span>
        </div>
      </template>
    </el-table-column>

    <el-table-column label="配额窗口 (5h / 7d)" min-width="215">
      <template #default="{ row }">
        <AccountQuotaCell :account="asAcc(row)" />
      </template>
    </el-table-column>

    <el-table-column label="出口代理与客户端身份" min-width="195">
      <template #default="{ row }">
        <div class="cxh-cell-main">
          <span v-if="asAcc(row).proxy_display" class="cxh-proxy-badge cxh-mono">
            {{ asAcc(row).proxy_display }}
          </span>
          <el-tag v-else size="small" type="info" effect="plain">直连</el-tag>
        </div>
        <el-tooltip
          :content="summarizeClientIdentity(asAcc(row).originator, asAcc(row).user_agent).detail"
          placement="top"
        >
          <div class="cxh-cell-sub cxh-ellipsis">
            {{ summarizeClientIdentity(asAcc(row).originator, asAcc(row).user_agent).badge }}
          </div>
        </el-tooltip>
      </template>
    </el-table-column>

    <el-table-column label="单账号 API Key" min-width="205">
      <template #default="{ row }">
        <div class="cxh-ak-code cxh-mono">
          <el-icon><Key /></el-icon>
          <span>{{ maskApiKey(asAcc(row).account_api_key, asAcc(row).account_api_key_prefix) }}</span>
        </div>
        <div class="cxh-ak-actions">
          <el-button
            size="small"
            type="primary"
            link
            :icon="CopyDocument"
            :disabled="!asAcc(row).account_api_key"
            @click="copyToClipboard(asAcc(row).account_api_key, `账号 #${asAcc(row).id} 单号 Key`)"
          >
            复制 Key
          </el-button>
          <el-button
            size="small"
            type="warning"
            link
            :icon="RefreshRight"
            :disabled="readonly"
            :loading="busyMap[`rotate:${asAcc(row).id}`]"
            @click="emit('rotate-key', asAcc(row))"
          >
            轮换
          </el-button>
        </div>
      </template>
    </el-table-column>

    <el-table-column label="操作" width="250" fixed="right">
      <template #default="{ row }">
        <div class="cxh-row-ops">
          <el-button
            size="small"
            link
            type="primary"
            :disabled="readonly"
            @click="emit('test-model', asAcc(row))"
          >
            测模型
          </el-button>
          <el-button
            size="small"
            link
            type="primary"
            :disabled="readonly"
            :loading="busyMap[`usage:${asAcc(row).id}`]"
            @click="emit('refresh-usage', asAcc(row))"
          >
            查配额
          </el-button>
          <el-button size="small" link type="primary" :disabled="readonly" @click="emit('reauth', asAcc(row))">
            重新授权
          </el-button>

          <el-dropdown trigger="click" :disabled="readonly" @command="(cmd: string) => handleMoreCommand(cmd, row)">
            <el-button size="small" link type="info" :disabled="readonly" :loading="busyMap[`test:${asAcc(row).id}`]">
              更多<el-icon class="el-icon--right"><ArrowDown /></el-icon>
            </el-button>
            <template #dropdown>
              <el-dropdown-menu>
                <el-dropdown-item
                  command="quick-test"
                  :disabled="readonly || busyMap[`test:${asAcc(row).id}`]"
                >
                  快速测活
                </el-dropdown-item>
                <el-dropdown-item command="reset" :disabled="readonly">
                  使用重置卡 ({{ asAcc(row).reset_credits_available }})
                </el-dropdown-item>
                <el-dropdown-item command="edit" :disabled="readonly">编辑配置</el-dropdown-item>
                <el-dropdown-item command="delete" divided class="cxh-danger-item" :disabled="readonly">
                  删除账号
                </el-dropdown-item>
              </el-dropdown-menu>
            </template>
          </el-dropdown>
        </div>
      </template>
    </el-table-column>
  </el-table>
</template>

<style scoped>
.cxh-accounts-table { width: 100%; }
.cxh-cell-main { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; }
.cxh-id-tag { font-size: 12px; color: #64748b; }
.cxh-acc-name { font-weight: 600; color: #0f172a; font-size: 13.5px; }
.cxh-cell-sub { margin-top: 4px; font-size: 12px; color: #64748b; }
.cxh-cell-sub.is-warn { color: #d97706; }
.cxh-ellipsis { white-space: nowrap; overflow: hidden; text-overflow: ellipsis; max-width: 180px; }
.cxh-telemetry-line { margin-top: 5px; display: flex; align-items: center; gap: 6px; font-size: 12px; }
.cxh-dot { width: 7px; height: 7px; border-radius: 50%; flex-shrink: 0; }
.cxh-dot.is-online { background: #22c55e; box-shadow: 0 0 0 3px rgba(34, 197, 94, 0.18); }
.cxh-dot.is-idle { background: #cbd5e1; }
.cxh-telemetry-online { color: #15803d; font-weight: 500; }
.cxh-proxy-badge {
  font-size: 12px;
  padding: 1px 6px;
  border-radius: 4px;
  background: #f1f5f9;
  color: #334155;
  border: 1px solid #e2e8f0;
}
.cxh-ak-code { display: flex; align-items: center; gap: 5px; font-size: 12px; color: #334155; }
.cxh-ak-actions { margin-top: 3px; display: flex; align-items: center; gap: 8px; }
.cxh-row-ops { display: flex; align-items: center; gap: 4px; flex-wrap: nowrap; }
:deep(.cxh-danger-item) { color: #dc2626 !important; }
</style>
