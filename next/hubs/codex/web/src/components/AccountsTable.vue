<script setup lang="ts">
import { ArrowDown, CopyDocument, RefreshRight } from '@element-plus/icons-vue'
import type { GptAccount } from '@/api/types'
import { copyToClipboard, localizeBilingualMessage, maskApiKey, t } from '@/kit'
import {
  formatAuthType,
  formatPlanLabel,
  formatStatusMeta,
  formatSubscriptionExpiry,
  planTagType
} from '@/utils/format'
import { summarizeClientIdentity } from '@/utils/presets'
import AccountQuotaCell from './AccountQuotaCell.vue'

defineProps<{
  accounts: GptAccount[]
  loading?: boolean
  busyMap: Record<string, boolean>
  readonly?: boolean
  /** The rows are the result of a search or filter. */
  filtered?: boolean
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

const accountName = (acc: GptAccount): string => acc.name || acc.email || t('common.unnamedAccount')
const accountContact = (acc: GptAccount): string => acc.email || acc.chatgpt_account_id

function statusTooltip(row: unknown): string {
  const acc = asAcc(row)
  const parts: string[] = []
  if (acc.status_reason) parts.push(t('accounts.reasonPrefix', { reason: localizeBilingualMessage(acc.status_reason) }))
  if (acc.last_error) parts.push(t('accounts.lastErrorPrefix', { error: localizeBilingualMessage(acc.last_error) }))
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
    :empty-text="filtered ? t('accounts.emptyFilteredText') : t('accounts.emptyText')"
  >
    <el-table-column :label="t('accounts.colAccount')" min-width="150">
      <template #default="{ row }">
        <div class="cxh-cell-main">
          <span class="cxh-id-tag cxh-mono">#{{ asAcc(row).id }}</span>
          <span class="cxh-acc-name cxh-ellipsis" :title="accountName(asAcc(row))">{{ accountName(asAcc(row)) }}</span>
          <el-tag size="small" :type="formatAuthType(asAcc(row).auth_type).type" effect="plain">
            {{ formatAuthType(asAcc(row).auth_type).label }}
          </el-tag>
        </div>
        <div class="cxh-cell-sub cxh-mono cxh-ellipsis" :title="accountContact(asAcc(row))">
          {{ accountContact(asAcc(row)) || '—' }}
        </div>
      </template>
    </el-table-column>

    <el-table-column :label="t('accounts.colPlan')" min-width="122">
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
            {{ t('accounts.resetCardCount', { count: asAcc(row).reset_credits_available }) }}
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

    <el-table-column :label="t('accounts.colStatusSession')" min-width="142">
      <template #default="{ row }">
        <div class="cxh-cell-main">
          <el-tooltip :disabled="!statusTooltip(row)" :content="statusTooltip(row)" placement="top" popper-class="cxh-tooltip">
            <el-tag size="small" :type="formatStatusMeta(asAcc(row).status).type">
              {{ formatStatusMeta(asAcc(row).status).label }}
            </el-tag>
          </el-tooltip>
        </div>
        <div class="cxh-session-line">
          <span class="cxh-dot" :class="asAcc(row).telemetry_online ? 'is-online' : 'is-idle'" />
          <span v-if="asAcc(row).telemetry_online" class="cxh-session-online">
            {{ t('accounts.sessionOnlineCount', { count: asAcc(row).telemetry_sessions }) }}
          </span>
          <span v-else class="cxh-muted-text">{{ t('accounts.sessionIdle') }}</span>
        </div>
      </template>
    </el-table-column>

    <el-table-column :label="t('accounts.colQuota')" min-width="150">
      <template #default="{ row }">
        <AccountQuotaCell :account="asAcc(row)" />
      </template>
    </el-table-column>

    <el-table-column :label="t('accounts.colAccountKey')" min-width="160">
      <template #default="{ row }">
        <div class="cxh-ak-code cxh-mono">
          {{ maskApiKey(asAcc(row).account_api_key, asAcc(row).account_api_key_prefix) }}
        </div>
        <div class="cxh-ak-actions">
          <el-button
            size="small"
            type="primary"
            link
            :icon="CopyDocument"
            :disabled="!asAcc(row).account_api_key"
            @click="copyToClipboard(asAcc(row).account_api_key, t('accounts.copyAccountKeyLabel', { id: asAcc(row).id }))"
          >
            {{ t('accounts.copyKeyBtn') }}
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
            {{ t('accounts.rotateBtn') }}
          </el-button>
        </div>
      </template>
    </el-table-column>

    <el-table-column :label="t('accounts.colProxyIdentity')" min-width="111">
      <template #default="{ row }">
        <div class="cxh-cell-main">
          <el-tooltip
            v-if="asAcc(row).proxy_display"
            :content="asAcc(row).proxy_display"
            placement="top"
            popper-class="cxh-tooltip"
          >
            <span class="cxh-proxy-badge cxh-mono cxh-ellipsis">{{ asAcc(row).proxy_display }}</span>
          </el-tooltip>
          <el-tag v-else size="small" type="info" effect="plain">{{ t('common.direct') }}</el-tag>
        </div>
        <el-tooltip
          :content="summarizeClientIdentity(asAcc(row).originator, asAcc(row).user_agent).detail"
          placement="top"
          popper-class="cxh-tooltip"
        >
          <div class="cxh-cell-sub cxh-ellipsis">
            {{ summarizeClientIdentity(asAcc(row).originator, asAcc(row).user_agent).badge }}
          </div>
        </el-tooltip>
        <div class="cxh-cell-sub cxh-timezone-line">
          {{ t('timezone.label') }}:
          <!-- Long names wrap after a slash. -->
          <template v-for="part in asAcc(row).effective_timezone.split(/(?<=\/)/)" :key="part">{{ part }}<wbr /></template>
        </div>
      </template>
    </el-table-column>

    <el-table-column :label="t('accounts.colActions')" width="112" fixed="right">
      <template #default="{ row }">
        <div class="cxh-row-ops">
          <el-button
            size="small"
            link
            type="primary"
            :disabled="readonly"
            @click="emit('test-model', asAcc(row))"
          >
            {{ t('accounts.testModelBtn') }}
          </el-button>
          <el-button
            size="small"
            link
            type="primary"
            :disabled="readonly"
            :loading="busyMap[`usage:${asAcc(row).id}`]"
            @click="emit('refresh-usage', asAcc(row))"
          >
            {{ t('accounts.refreshUsageBtn') }}
          </el-button>
          <el-button size="small" link type="primary" :disabled="readonly" @click="emit('reauth', asAcc(row))">
            {{ t('accounts.reauthBtn') }}
          </el-button>

          <el-dropdown trigger="click" :disabled="readonly" @command="(cmd: string) => handleMoreCommand(cmd, row)">
            <el-button size="small" link type="info" :disabled="readonly" :loading="busyMap[`test:${asAcc(row).id}`]">
              {{ t('common.more') }}<el-icon class="el-icon--right"><ArrowDown /></el-icon>
            </el-button>
            <template #dropdown>
              <el-dropdown-menu>
                <el-dropdown-item
                  command="quick-test"
                  :disabled="readonly || busyMap[`test:${asAcc(row).id}`]"
                >
                  {{ t('accounts.quickTestCmd') }}
                </el-dropdown-item>
                <el-dropdown-item command="reset" :disabled="readonly">
                  {{ t('accounts.useResetCmd', { count: asAcc(row).reset_credits_available }) }}
                </el-dropdown-item>
                <el-dropdown-item command="edit" :disabled="readonly">{{ t('accounts.editCmd') }}</el-dropdown-item>
                <el-dropdown-item command="delete" divided class="cxh-danger-item" :disabled="readonly">
                  {{ t('accounts.deleteCmd') }}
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
.cxh-accounts-table :deep(.cell) { padding: 0 6px; }
.cxh-cell-main { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; }
.cxh-id-tag { font-size: 12px; color: var(--cxh-muted); }
.cxh-acc-name { max-width: 100%; font-weight: 600; color: var(--cxh-text); font-size: 13.5px; }
.cxh-cell-sub { margin-top: 4px; font-size: 12px; color: var(--cxh-muted); }
.cxh-cell-sub.is-warn { color: var(--cxh-warn-text); }
.cxh-timezone-line { overflow-wrap: anywhere; line-height: 1.4; }
.cxh-session-line { margin-top: 5px; white-space: nowrap; display: flex; align-items: center; gap: 6px; font-size: 12px; }
.cxh-dot { width: 7px; height: 7px; border-radius: 50%; flex-shrink: 0; }
.cxh-dot.is-online { background: var(--cxh-dot-online); box-shadow: 0 0 0 3px var(--cxh-dot-online-ring); }
.cxh-dot.is-idle { background: var(--cxh-subtle); }
.cxh-session-online { color: var(--cxh-success-text); font-weight: 500; }
.cxh-proxy-badge {
  max-width: 100%;
  font-size: 12px;
  padding: 1px 6px;
  border-radius: 4px;
  background: var(--cxh-surface-muted);
  color: var(--cxh-text-secondary);
  border: 1px solid var(--cxh-border);
}
.cxh-ak-code { font-size: 11.5px; white-space: nowrap; color: var(--cxh-text-secondary); }
.cxh-ak-actions { margin-top: 3px; display: flex; align-items: center; gap: 8px; }
.cxh-row-ops { display: flex; align-items: center; gap: 6px 10px; flex-wrap: wrap; }
.cxh-row-ops .el-button + .el-button,
.cxh-ak-actions .el-button + .el-button { margin-left: 0; }
:deep(.cxh-danger-item) { color: var(--cxh-danger-text) !important; }
</style>
