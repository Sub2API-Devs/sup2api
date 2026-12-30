<script setup lang="ts">
import { formatDateTime } from '@subhub/web-kit'
import { ArrowDown } from '@element-plus/icons-vue'
import type { GrokAccount } from '@/api/types'
import { localizeBilingualMessage, maskApiKey, t } from '@/kit'
import { busyKey, type RowAction } from '@/stores/hub'
import { formatAccountLabel, formatAuthType, formatPlanLabel, formatStatusMeta, planTagType } from '@/utils/format'
import { summarizeIdentity } from '@/utils/identity'
import AccountQuotaCell from './AccountQuotaCell.vue'

const props = defineProps<{
  accounts: GrokAccount[]
  loading?: boolean
  busyMap: Record<string, boolean>
  readonly?: boolean
  /** The rows are the result of a search or filter. */
  filtered?: boolean
}>()

type RowEvent = 'test' | 'test-model' | 'refresh-usage' | 'monthly-bill' | 'reauth' | 'copy-key' | 'show-key' | 'rotate-key' | 'edit' | 'delete'

const emit = defineEmits<{ (e: RowEvent, row: GrokAccount): void }>()

const asAcc = (row: unknown): GrokAccount => row as GrokAccount
const isBusy = (action: RowAction, row: unknown): boolean => Boolean(props.busyMap[busyKey(action, asAcc(row).id)])

/** The ways to tell an account apart, without the one already shown as its name. */
function accountLines(acc: GrokAccount): string[] {
  const title = acc.name || formatAccountLabel(acc)
  return [
    acc.email === title ? '' : acc.email,
    acc.user_id && acc.user_id !== title ? t('accounts.userId', { id: acc.user_id }) : '',
    acc.team_id ? t('accounts.teamId', { id: acc.team_id }) : ''
  ].filter(Boolean)
}

const lastError = (acc: GrokAccount): string => localizeBilingualMessage(acc.last_error || acc.status_reason)

function statusTooltip(acc: GrokAccount): string {
  const lines: string[] = []
  if (acc.status_reason) lines.push(t('accounts.reason', { reason: localizeBilingualMessage(acc.status_reason) }))
  if (acc.last_error) {
    lines.push(t('accounts.lastError', { time: formatDateTime(acc.last_error_at), error: localizeBilingualMessage(acc.last_error) }))
  }
  if (acc.token_expires_at) lines.push(t('accounts.tokenExpires', { time: formatDateTime(acc.token_expires_at) }))
  return lines.join('\n')
}

function identityTooltip(acc: GrokAccount): string {
  return [
    summarizeIdentity(acc).detail,
    t('accounts.agentId', { id: acc.agent_id || '—' }),
    t('accounts.baseUrl', { url: acc.base_url || t('common.followGlobal') }),
    t('accounts.proxy', { proxy: acc.proxy_display || t('common.directUnset') })
  ].join('\n')
}

const shortBaseUrl = (url: string): string => url.replace(/^https?:\/\//, '')
</script>

<template>
  <el-table
    v-loading="loading"
    :data="accounts"
    row-key="id"
    stripe
    class="cxh-accounts-table"
    :empty-text="filtered ? t('accounts.emptyFiltered') : t('accounts.empty')"
  >
    <el-table-column :label="t('accounts.colAccount')" min-width="175">
      <template #default="{ row }">
        <div class="cxh-cell-main">
          <span class="cxh-id-tag cxh-mono">#{{ asAcc(row).id }}</span>
          <span class="cxh-acc-name cxh-ellipsis" :title="asAcc(row).name || formatAccountLabel(asAcc(row))">
            {{ asAcc(row).name || formatAccountLabel(asAcc(row)) }}
          </span>
          <el-tag size="small" :type="formatAuthType(asAcc(row).auth_type).type" effect="plain">
            {{ formatAuthType(asAcc(row).auth_type).label }}
          </el-tag>
        </div>
        <div v-for="line in accountLines(asAcc(row))" :key="line" class="cxh-cell-sub cxh-ellipsis" :title="line">{{ line }}</div>
      </template>
    </el-table-column>

    <el-table-column :label="t('accounts.colPlanQuota')" min-width="185">
      <template #default="{ row }">
        <el-tag size="small" :type="planTagType(asAcc(row).plan_type)" effect="light">
          {{ formatPlanLabel(asAcc(row).plan_type) }}
        </el-tag>
        <AccountQuotaCell :account="asAcc(row)" />
      </template>
    </el-table-column>

    <el-table-column :label="t('accounts.colStatus')" min-width="150">
      <template #default="{ row }">
        <el-tooltip :disabled="!statusTooltip(asAcc(row))" :content="statusTooltip(asAcc(row))" placement="top" popper-class="cxh-tooltip">
          <div>
            <el-tag size="small" :type="formatStatusMeta(asAcc(row).status).type">
              {{ formatStatusMeta(asAcc(row).status).label }}
            </el-tag>
            <div v-if="lastError(asAcc(row))" class="cxh-cell-sub cxh-ellipsis is-error">{{ lastError(asAcc(row)) }}</div>
          </div>
        </el-tooltip>
        <div class="cxh-session-line" :class="{ 'is-online': asAcc(row).active_sessions > 0 }">
          <span class="cxh-dot" />
          {{ asAcc(row).active_sessions > 0 ? t('accounts.sessionCount', { count: asAcc(row).active_sessions }) : t('accounts.sessionIdle') }}
        </div>
        <div class="cxh-cell-sub">{{ t('accounts.requestCount', { count: asAcc(row).total_requests }) }}</div>
        <div v-if="asAcc(row).last_used_at" class="cxh-cell-sub">{{ formatDateTime(asAcc(row).last_used_at) }}</div>
      </template>
    </el-table-column>

    <el-table-column :label="t('accounts.colIdentity')" min-width="150">
      <template #default="{ row }">
        <el-tooltip :content="identityTooltip(asAcc(row))" placement="top" popper-class="cxh-tooltip">
          <div>
            <div class="cxh-identity-name cxh-ellipsis">{{ summarizeIdentity(asAcc(row)).badge }}</div>
            <div class="cxh-cell-sub cxh-mono cxh-ellipsis">{{ asAcc(row).agent_id || '—' }}</div>
            <div class="cxh-cell-sub cxh-ellipsis">{{ shortBaseUrl(asAcc(row).base_url) || t('accounts.defaultBaseUrl') }}</div>
            <div class="cxh-cell-sub cxh-ellipsis">{{ asAcc(row).proxy_display || t('common.direct') }}</div>
          </div>
        </el-tooltip>
      </template>
    </el-table-column>

    <el-table-column :label="t('accounts.colKey')" min-width="160">
      <template #default="{ row }">
        <div class="cxh-key-code cxh-mono">{{ maskApiKey(asAcc(row).account_api_key, asAcc(row).account_api_key_prefix) }}</div>
        <div class="cxh-row-ops">
          <el-button size="small" type="primary" link :disabled="readonly || isBusy('reveal', row)" @click="emit('copy-key', asAcc(row))">
            {{ t('common.copy') }}
          </el-button>
          <el-button size="small" type="primary" link :disabled="readonly || isBusy('reveal', row)" @click="emit('show-key', asAcc(row))">
            {{ t('accounts.showKeyBtn') }}
          </el-button>
          <el-button size="small" type="warning" link :disabled="readonly" :loading="isBusy('rotate', row)" @click="emit('rotate-key', asAcc(row))">
            {{ t('accounts.rotateBtn') }}
          </el-button>
        </div>
      </template>
    </el-table-column>

    <el-table-column :label="t('accounts.colActions')" width="128" fixed="right">
      <template #default="{ row }">
        <div class="cxh-row-ops">
          <el-button size="small" link type="primary" :disabled="readonly" :loading="isBusy('test', row)" @click="emit('test', asAcc(row))">
            {{ t('accounts.quickTestBtn') }}
          </el-button>
          <el-button size="small" link type="primary" :disabled="readonly" @click="emit('test-model', asAcc(row))">
            {{ t('accounts.testModelBtn') }}
          </el-button>
          <el-button size="small" link type="primary" :disabled="readonly" :loading="isBusy('usage', row)" @click="emit('refresh-usage', asAcc(row))">
            {{ t('accounts.refreshUsageBtn') }}
          </el-button>
          <el-dropdown trigger="click" :disabled="readonly" @command="(event: RowEvent) => emit(event, asAcc(row))">
            <el-button size="small" link type="info" :disabled="readonly">
              {{ t('common.more') }}<el-icon class="el-icon--right"><ArrowDown /></el-icon>
            </el-button>
            <template #dropdown>
              <el-dropdown-menu>
                <el-dropdown-item command="monthly-bill">{{ t('accounts.monthlyBillBtn') }}</el-dropdown-item>
                <el-dropdown-item command="reauth">{{ t('accounts.reauthBtn') }}</el-dropdown-item>
                <el-dropdown-item command="edit">{{ t('accounts.editBtn') }}</el-dropdown-item>
                <el-dropdown-item command="delete" divided class="cxh-danger-item">{{ t('accounts.deleteBtn') }}</el-dropdown-item>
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
.cxh-cell-sub { margin-top: 2px; font-size: 11.5px; line-height: 1.45; color: var(--cxh-muted); }
.cxh-cell-sub.is-error { color: var(--cxh-danger-text); }
.cxh-session-line { margin-top: 4px; display: flex; align-items: center; gap: 6px; font-size: 12px; color: var(--cxh-muted); }
.cxh-session-line.is-online { color: var(--cxh-success-text); font-weight: 500; }
.cxh-dot { width: 7px; height: 7px; border-radius: 50%; flex-shrink: 0; background: var(--cxh-subtle); }
.is-online .cxh-dot { background: var(--cxh-dot-online); box-shadow: 0 0 0 3px var(--cxh-dot-online-ring); }
.cxh-identity-name { font-size: 12.5px; font-weight: 500; color: var(--cxh-text-secondary); }
.cxh-key-code { font-size: 11.5px; white-space: nowrap; color: var(--cxh-text-secondary); }
.cxh-row-ops { display: flex; align-items: center; gap: 4px 10px; flex-wrap: wrap; }
.cxh-row-ops .el-button + .el-button { margin-left: 0; }
:deep(.cxh-danger-item) { color: var(--cxh-danger-text) !important; }
</style>
