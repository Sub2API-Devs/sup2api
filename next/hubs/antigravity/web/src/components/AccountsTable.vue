<script setup lang="ts">
import { ArrowDown } from '@element-plus/icons-vue'
import type { HubAccount } from '@/api/types'
import { t } from '@/kit'
import { accountLabel, planTag } from '@/utils/format'
import AccountQuotaCell from './AccountQuotaCell.vue'
import AccountStatusCell from './AccountStatusCell.vue'
import EgressSummary from './EgressSummary.vue'

defineProps<{
  accounts: HubAccount[]
  loading?: boolean
  emptyText: string
  /** Running row actions by "<action>:<account id>". */
  busy: Set<string>
  readonly?: boolean
}>()

const emit = defineEmits<{
  (e: 'test' | 'refresh-usage' | 'check-egress' | 'reauth' | 'edit' | 'rotate-key' | 'delete', row: HubAccount): void
}>()

// el-table hands its rows out untyped.
const acc = (row: unknown): HubAccount => row as HubAccount

function handleCommand(command: 'edit' | 'rotate-key' | 'delete', row: unknown) {
  emit(command, acc(row))
}
</script>

<template>
  <el-table v-loading="loading" :data="accounts" row-key="id" class="agh-accounts" :empty-text="emptyText">
    <el-table-column :label="t('accounts.colAccount')" min-width="195">
      <template #default="{ row }">
        <div class="agh-cell">
          <div class="agh-line">
            <span class="cxh-mono cxh-muted-text">#{{ acc(row).id }}</span>
            <span class="agh-name cxh-ellipsis" :title="accountLabel(acc(row))">{{ accountLabel(acc(row)) }}</span>
          </div>
          <div v-if="acc(row).email" class="cxh-muted-text cxh-ellipsis" :title="acc(row).email">{{ acc(row).email }}</div>
          <div>
            <el-tag v-if="planTag(acc(row)).planLabel" size="small" :type="planTag(acc(row)).planTag" data-testid="plan-tag">
              {{ planTag(acc(row)).planLabel }}
            </el-tag>
          </div>
          <div class="cxh-muted-text cxh-ellipsis" :title="acc(row).project_id">
            {{ acc(row).project_id ? t('accounts.projectId', { id: acc(row).project_id }) : t('accounts.noProject') }}
          </div>
          <div v-if="acc(row).key_prefix" class="cxh-muted-text cxh-ellipsis">
            {{ t('accounts.accountKey', { prefix: acc(row).key_prefix }) }}
          </div>
        </div>
      </template>
    </el-table-column>

    <el-table-column :label="t('accounts.colStatus')" min-width="205">
      <template #default="{ row }">
        <AccountStatusCell :account="acc(row)" />
      </template>
    </el-table-column>

    <el-table-column :label="t('accounts.colQuota')" min-width="225">
      <template #default="{ row }">
        <AccountQuotaCell
          :quota="acc(row).quota"
          :refreshing="busy.has(`refresh-usage:${acc(row).id}`)"
          :readonly="readonly"
          @refresh="emit('refresh-usage', acc(row))"
        />
      </template>
    </el-table-column>

    <el-table-column :label="t('accounts.colEgress')" min-width="210">
      <template #default="{ row }">
        <div class="agh-cell">
          <div class="cxh-muted-text cxh-mono cxh-ellipsis" :title="acc(row).proxy_display">
            {{ acc(row).has_proxy ? acc(row).proxy_display : t('common.directUnset') }}
          </div>
          <EgressSummary v-if="acc(row).egress" :egress="acc(row).egress!" />
          <span v-else class="cxh-muted-text">{{ t('egress.unchecked') }}</span>
          <div>
            <el-button
              size="small"
              link
              type="primary"
              :loading="busy.has(`check-egress:${acc(row).id}`)"
              :disabled="readonly"
              data-testid="btn-check-egress"
              @click="emit('check-egress', acc(row))"
            >
              {{ t('egress.checkBtn') }}
            </el-button>
          </div>
        </div>
      </template>
    </el-table-column>

    <el-table-column :label="t('accounts.colActions')" width="105" fixed="right">
      <template #default="{ row }">
        <div class="agh-ops">
          <el-button size="small" link type="primary" :disabled="readonly" data-testid="btn-test" @click="emit('test', acc(row))">
            {{ t('accounts.testBtn') }}
          </el-button>
          <el-button size="small" link type="primary" :disabled="readonly" data-testid="btn-reauth" @click="emit('reauth', acc(row))">
            {{ t('accounts.reauthBtn') }}
          </el-button>
          <el-dropdown trigger="click" :disabled="readonly" @command="handleCommand($event, row)">
            <el-button size="small" link type="info" :disabled="readonly" :loading="busy.has(`rotate-key:${acc(row).id}`)">
              {{ t('common.more') }}<el-icon class="el-icon--right"><ArrowDown /></el-icon>
            </el-button>
            <template #dropdown>
              <el-dropdown-menu>
                <el-dropdown-item command="edit">{{ t('accounts.editCmd') }}</el-dropdown-item>
                <el-dropdown-item command="rotate-key">{{ t('accounts.rotateCmd') }}</el-dropdown-item>
                <el-dropdown-item command="delete" divided>
                  <span class="agh-danger">{{ t('accounts.deleteCmd') }}</span>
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
.agh-accounts { width: 100%; }
.agh-accounts :deep(.cell) { padding: 0 8px; }
.agh-accounts :deep(td.el-table__cell) { vertical-align: top; }
.agh-cell { display: flex; flex-direction: column; gap: 3px; min-width: 0; }
.agh-line { display: flex; align-items: center; gap: 6px; min-width: 0; }
.agh-name { font-size: 13.5px; font-weight: 600; color: var(--cxh-text); }
.agh-ops { display: flex; flex-direction: column; align-items: flex-start; gap: 6px; }
.agh-ops .el-button + .el-button { margin-left: 0; }
.agh-danger { color: var(--cxh-danger-text); }
</style>
