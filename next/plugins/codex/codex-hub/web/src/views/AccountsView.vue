<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { Connection, Plus, Refresh, Search } from '@element-plus/icons-vue'
import {
  consumeAccountResetCredit,
  deleteAccount,
  refreshAccountUsage,
  testAccountLiveness
} from '@/api/hub'
import { useCurrentUser } from '@/api/client'
import type { GptAccount } from '@/api/types'
import { useAutoRefreshSubscription } from '@/composables/useAutoRefresh'
import { createHubStore } from '@/stores/hub'
import { PLAN_FILTER_OPTIONS } from '@/utils/format'
import AccountOverviewCards from '@/components/AccountOverviewCards.vue'
import AccountsTable from '@/components/AccountsTable.vue'
import AccountAuthDialog from '@/components/AccountAuthDialog.vue'
import AccountEditDialog from '@/components/AccountEditDialog.vue'
import AccountModelTestDialog from '@/components/AccountModelTestDialog.vue'
import AccountKeyResultBox from '@/components/AccountKeyResultBox.vue'

const { isViewer } = useCurrentUser()
const {
  loading,
  overviewLoading,
  stats,
  filters,
  accounts,
  total,
  busyMap,
  rotatedKeyDialog,
  loadDashboard,
  applyFilterChange,
  closeRotatedKeyDialog,
  rotateKey
} = createHubStore()
const batchRefreshing = ref(false)

const authDialogVisible = ref(false)
const reauthTarget = ref<GptAccount | null>(null)
const editDialogVisible = ref(false)
const editTarget = ref<GptAccount | null>(null)
const modelTestDialogVisible = ref(false)
const modelTestTarget = ref<GptAccount | null>(null)

onMounted(() => void loadDashboard(false))
useAutoRefreshSubscription((silent) => loadDashboard(silent))

function handleFilterChange() {
  void applyFilterChange()
}

function openCreateDialog() {
  reauthTarget.value = null
  authDialogVisible.value = true
}

function openReauthDialog(row: GptAccount) {
  reauthTarget.value = row
  authDialogVisible.value = true
}

function openEditDialog(row: GptAccount) {
  editTarget.value = row
  editDialogVisible.value = true
}

function openSingleModelTestDialog(row: GptAccount) {
  modelTestTarget.value = row
  modelTestDialogVisible.value = true
}

function openBatchModelTestDialog() {
  modelTestTarget.value = null
  modelTestDialogVisible.value = true
}

async function handleBatchRefresh() {
  batchRefreshing.value = true
  try {
    if (accounts.value.length > 0) {
      await Promise.allSettled(accounts.value.map((acc) => refreshAccountUsage(acc.id, true)))
    }
    await loadDashboard(true)
    ElMessage.success(`已完成 ${accounts.value.length} 个账号状态与配额刷新`)
  } finally {
    batchRefreshing.value = false
  }
}

async function handleTestAccount(row: GptAccount) {
  const key = `test:${row.id}`
  busyMap[key] = true
  try {
    const res = await testAccountLiveness(row.id)
    const modelTag = res.response_model || res.model ? ` [${res.response_model || res.model}]` : ''
    const latency = typeof res.latency_ms === 'number' ? ` · ${res.latency_ms} ms` : ''
    const detail = res.output_text || res.message
    if (res.ok) {
      ElMessage.success(`账号 #${row.id} 快速测活正常${modelTag}${latency}${detail ? ` (${detail})` : ''}`)
    } else {
      ElMessage.warning(`账号 #${row.id} 快速测活异常${modelTag}${latency}${detail ? `：${detail}` : ''}`)
    }
    await loadDashboard(true)
  } catch {
    // Handled by apiRequest
  } finally {
    busyMap[key] = false
  }
}

async function handleRefreshUsage(row: GptAccount) {
  const key = `usage:${row.id}`
  busyMap[key] = true
  try {
    await refreshAccountUsage(row.id)
    ElMessage.success(`已刷新账号 #${row.id} 配额与重置卡快照`)
    await loadDashboard(true)
  } catch {
    // Handled by apiRequest
  } finally {
    busyMap[key] = false
  }
}

async function handleRotateKey(row: GptAccount) {
  const confirmed = await ElMessageBox.confirm(
    `轮换账号 #${row.id} (${row.email || row.name}) 的单号 API Key 后，旧的 cxh_ak_... 将立即失效，需同步更新到 sup2api 账号凭证。确认继续？`,
    '轮换单账号 API Key',
    { type: 'warning', confirmButtonText: '确认轮换', cancelButtonText: '取消' }
  ).catch(() => false)
  if (!confirmed) return

  try {
    await rotateKey(row)
  } catch {
    // Handled by apiRequest
  }
}

async function handleConsumeReset(row: GptAccount) {
  const usageDesc = `5h: ${row.quota_5h_percent ?? '—'}% / 7d: ${row.quota_7d_percent ?? '—'}%`
  const confirmed = await ElMessageBox.confirm(
    `将核销账号 #${row.id} (${row.email || row.name}) 的 1 张官方重置卡（当前剩余 ${row.reset_credits_available} 张，用量 ${usageDesc}），立即清零用量窗口并轮换本地会话槽。操作不可撤销，是否继续？`,
    '使用官方重置卡',
    { type: 'warning', confirmButtonText: '立即核销重置', cancelButtonText: '取消' }
  ).catch(() => false)
  if (!confirmed) return

  try {
    const res = await consumeAccountResetCredit(row.id)
    ElMessage.success(res.message || `已核销重置卡，清零 ${res.windows_reset} 个用量窗口`)
    await loadDashboard(true)
  } catch {
    // Handled by apiRequest
  }
}

async function handleDeleteAccount(row: GptAccount) {
  const confirmed = await ElMessageBox.confirm(
    `确定永久删除账号 #${row.id} (${row.email || row.name}) 及其绑定的单号 API Key 吗？`,
    '删除账号确认',
    { type: 'error', confirmButtonText: '确认删除', cancelButtonText: '取消' }
  ).catch(() => false)
  if (!confirmed) return

  try {
    await deleteAccount(row.id)
    ElMessage.success(`账号 #${row.id} 已删除`)
    await loadDashboard(true)
  } catch {
    // Handled by apiRequest
  }
}
</script>

<template>
  <div>
    <div class="cxh-page-header">
      <div>
        <h2 class="cxh-page-title">账号状态大盘</h2>
        <p class="cxh-page-subtitle">
          集中托管 GPT 真实凭证、独立住宅代理与 0.180.0 遥测驻留会话，向 sup2api 签发单账号隔离密钥
        </p>
      </div>
      <div class="cxh-header-actions">
        <el-button :icon="Connection" :disabled="isViewer" @click="openBatchModelTestDialog">
          批量测模型
        </el-button>
        <el-button :icon="Refresh" :loading="batchRefreshing" :disabled="isViewer" @click="handleBatchRefresh">
          批量刷新
        </el-button>
        <el-button type="primary" :icon="Plus" :disabled="isViewer" @click="openCreateDialog">
          + 新建 / 授权账号
        </el-button>
      </div>
    </div>

    <AccountOverviewCards :stats="stats" :loading="overviewLoading" />

    <el-card shadow="never" class="cxh-card">
      <div class="cxh-toolbar">
        <el-input
          v-model="filters.search"
          placeholder="搜索名称 / 邮箱 / ChatGPT Account ID"
          :prefix-icon="Search"
          clearable
          style="width: 280px"
          @clear="handleFilterChange"
          @keyup.enter="handleFilterChange"
        />

        <el-select v-model="filters.status" style="width: 155px" @change="handleFilterChange">
          <el-option label="全部状态" value="all" />
          <el-option label="启用 (active)" value="active" />
          <el-option label="限流中 (rate_limited)" value="rate_limited" />
          <el-option label="凭证失效 (auth_expired)" value="auth_expired" />
          <el-option label="异常 (error)" value="error" />
          <el-option label="已禁用 (disabled)" value="disabled" />
        </el-select>

        <el-select v-model="filters.plan_type" style="width: 150px" @change="handleFilterChange">
          <el-option
            v-for="opt in PLAN_FILTER_OPTIONS"
            :key="opt.value"
            :label="opt.label"
            :value="opt.value"
          />
        </el-select>

        <el-button type="primary" plain @click="handleFilterChange">查询</el-button>
      </div>

      <AccountsTable
        :accounts="accounts"
        :loading="loading"
        :busy-map="busyMap"
        :readonly="isViewer"
        @test="handleTestAccount"
        @test-model="openSingleModelTestDialog"
        @refresh-usage="handleRefreshUsage"
        @reauth="openReauthDialog"
        @rotate-key="handleRotateKey"
        @consume-reset="handleConsumeReset"
        @edit="openEditDialog"
        @delete="handleDeleteAccount"
      />

      <div class="cxh-pagination">
        <el-pagination
          v-model:current-page="filters.page"
          v-model:page-size="filters.page_size"
          :page-sizes="[10, 20, 50, 100]"
          :total="total"
          layout="total, sizes, prev, pager, next"
          @current-change="() => loadDashboard(false)"
          @size-change="handleFilterChange"
        />
      </div>
    </el-card>

    <AccountAuthDialog
      v-model:visible="authDialogVisible"
      :reauth-account="reauthTarget"
      @completed="() => loadDashboard(true)"
    />

    <AccountEditDialog
      v-model:visible="editDialogVisible"
      :account="editTarget"
      @saved="() => loadDashboard(true)"
    />

    <AccountModelTestDialog
      v-model:visible="modelTestDialogVisible"
      :account="modelTestTarget"
      :accounts="accounts"
      @completed="() => loadDashboard(true)"
    />

    <el-dialog v-model="rotatedKeyDialog.visible" title="单账号 API Key 已轮换" width="560px">
      <AccountKeyResultBox
        title="已签发新的单账号 API Key（旧密钥已作废）"
        :account="rotatedKeyDialog.account"
        :account-api-key="rotatedKeyDialog.apiKey"
      />
      <template #footer>
        <el-button type="primary" @click="closeRotatedKeyDialog">我已复制，关闭</el-button>
      </template>
    </el-dialog>
  </div>
</template>

<style scoped>
.cxh-header-actions { display: flex; align-items: center; gap: 10px; }
.cxh-toolbar { display: flex; align-items: center; gap: 10px; margin-bottom: 14px; flex-wrap: wrap; }
.cxh-pagination { margin-top: 16px; display: flex; justify-content: flex-end; }
</style>
