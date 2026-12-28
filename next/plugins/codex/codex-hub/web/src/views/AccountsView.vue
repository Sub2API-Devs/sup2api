<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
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
import { localizeBilingualMessage, usePreferences } from '@/composables/usePreferences'
import { ACCOUNT_STATUSES, formatAccountLabel, formatStatusMeta, getPlanFilterOptions } from '@/utils/format'
import AccountOverviewCards from '@/components/AccountOverviewCards.vue'
import AccountsTable from '@/components/AccountsTable.vue'
import AccountAuthDialog from '@/components/AccountAuthDialog.vue'
import AccountEditDialog from '@/components/AccountEditDialog.vue'
import AccountModelTestDialog from '@/components/AccountModelTestDialog.vue'
import AccountKeyResultBox from '@/components/AccountKeyResultBox.vue'

const { t } = usePreferences()
const { isViewer } = useCurrentUser()
const {
  loading,
  overviewLoading,
  stats,
  filters,
  accounts,
  total,
  filtered,
  busyMap,
  rotatedKeyDialog,
  loadDashboard,
  applyFilterChange,
  closeRotatedKeyDialog,
  rotateKey
} = createHubStore()
const batchRefreshing = ref(false)

const planFilterOptions = computed(() => getPlanFilterOptions())
const statusFilterOptions = computed(() => [
  { value: 'all', label: t('status.all') },
  ...ACCOUNT_STATUSES.map((value) => ({ value, label: formatStatusMeta(value).label }))
])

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
    const results = await Promise.allSettled(
      accounts.value.map((acc) => refreshAccountUsage(acc.id, true))
    )
    await loadDashboard(true)
    const failed = results.filter((res) => res.status === 'rejected').length
    const count = results.length - failed
    if (failed > 0) {
      ElMessage.warning(t('accounts.batchRefreshedPartialToast', { count, failed }))
    } else {
      ElMessage.success(t('accounts.batchRefreshedToast', { count }))
    }
  } finally {
    batchRefreshing.value = false
  }
}

async function handleTestAccount(row: GptAccount) {
  const key = `test:${row.id}`
  busyMap[key] = true
  try {
    const res = await testAccountLiveness(row.id)
    const model = res.response_model || res.model
    const detail = res.output_text || localizeBilingualMessage(res.message ?? '')
    const params = {
      id: row.id,
      model: model ? ` [${model}]` : '',
      latency: typeof res.latency_ms === 'number' ? ` · ${res.latency_ms} ms` : '',
      detail: detail ? ` (${detail})` : ''
    }
    if (res.ok) {
      ElMessage.success(t('accounts.quickTestOkToast', params))
    } else {
      ElMessage.warning(t('accounts.quickTestWarnToast', params))
    }
  } catch {
    // Handled by apiRequest
  } finally {
    busyMap[key] = false
    await loadDashboard(true)
  }
}

async function handleRefreshUsage(row: GptAccount) {
  const key = `usage:${row.id}`
  busyMap[key] = true
  try {
    await refreshAccountUsage(row.id)
    ElMessage.success(t('accounts.usageRefreshedToast', { id: row.id }))
  } catch {
    // Handled by apiRequest
  } finally {
    busyMap[key] = false
    // A failure can change the account status too (e.g. rejected upstream token).
    await loadDashboard(true)
  }
}

async function handleRotateKey(row: GptAccount) {
  const confirmed = await ElMessageBox.confirm(
    t('accounts.rotateConfirmBody', { id: row.id, name: formatAccountLabel(row) }),
    t('accounts.rotateConfirmTitle'),
    { type: 'warning', confirmButtonText: t('accounts.rotateConfirmOk'), cancelButtonText: t('common.cancel') }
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
    t('accounts.resetConfirmBody', {
      id: row.id,
      name: formatAccountLabel(row),
      remaining: row.reset_credits_available,
      usage: usageDesc
    }),
    t('accounts.resetConfirmTitle'),
    { type: 'warning', confirmButtonText: t('accounts.resetConfirmOk'), cancelButtonText: t('common.cancel') }
  ).catch(() => false)
  if (!confirmed) return

  try {
    const res = await consumeAccountResetCredit(row.id)
    ElMessage.success(t('accounts.resetSuccessToast', { count: res.windows_reset }))
  } catch {
    // Handled by apiRequest
  } finally {
    await loadDashboard(true)
  }
}

async function handleDeleteAccount(row: GptAccount) {
  const confirmed = await ElMessageBox.confirm(
    t('accounts.deleteConfirmBody', { id: row.id, name: formatAccountLabel(row) }),
    t('accounts.deleteConfirmTitle'),
    { type: 'error', confirmButtonText: t('accounts.deleteConfirmOk'), cancelButtonText: t('common.cancel') }
  ).catch(() => false)
  if (!confirmed) return

  try {
    await deleteAccount(row.id)
    ElMessage.success(t('accounts.deletedToast', { id: row.id }))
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
        <h2 class="cxh-page-title">{{ t('accounts.title') }}</h2>
        <p class="cxh-page-subtitle">
          {{ t('accounts.subtitle') }}
        </p>
      </div>
      <div class="cxh-header-actions">
        <el-button :icon="Connection" :disabled="isViewer" @click="openBatchModelTestDialog">
          {{ t('accounts.batchTestBtn') }}
        </el-button>
        <el-button :icon="Refresh" :loading="batchRefreshing" :disabled="isViewer" @click="handleBatchRefresh">
          {{ t('accounts.batchRefreshBtn') }}
        </el-button>
        <el-button type="primary" :icon="Plus" :disabled="isViewer" @click="openCreateDialog">
          {{ t('accounts.createBtn') }}
        </el-button>
      </div>
    </div>

    <AccountOverviewCards :stats="stats" :loading="overviewLoading" />

    <el-card shadow="never" class="cxh-card">
      <div class="cxh-toolbar">
        <el-input
          v-model="filters.search"
          :placeholder="t('accounts.searchPlaceholder')"
          :prefix-icon="Search"
          clearable
          style="width: 310px"
          @clear="handleFilterChange"
          @keyup.enter="handleFilterChange"
        />

        <el-select v-model="filters.status" style="width: 155px" @change="handleFilterChange">
          <el-option
            v-for="opt in statusFilterOptions"
            :key="opt.value"
            :label="opt.label"
            :value="opt.value"
          />
        </el-select>

        <el-select v-model="filters.plan_type" style="width: 150px" @change="handleFilterChange">
          <el-option
            v-for="opt in planFilterOptions"
            :key="opt.value"
            :label="opt.label"
            :value="opt.value"
          />
        </el-select>

        <el-button type="primary" plain @click="handleFilterChange">{{ t('common.search') }}</el-button>
      </div>

      <AccountsTable
        :accounts="accounts"
        :loading="loading"
        :busy-map="busyMap"
        :readonly="isViewer"
        :filtered="filtered"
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

    <el-dialog v-model="rotatedKeyDialog.visible" :title="t('accounts.rotatedDialogTitle')" width="560px">
      <AccountKeyResultBox
        :title="t('accounts.rotatedBoxTitle')"
        :account="rotatedKeyDialog.account"
        :account-api-key="rotatedKeyDialog.apiKey"
      />
      <template #footer>
        <el-button type="primary" @click="closeRotatedKeyDialog">{{ t('common.copiedCloseBtn') }}</el-button>
      </template>
    </el-dialog>
  </div>
</template>

<style scoped>
.cxh-header-actions { display: flex; align-items: center; gap: 10px; }
.cxh-toolbar { display: flex; align-items: center; gap: 10px; margin-bottom: 14px; flex-wrap: wrap; }
.cxh-pagination { margin-top: 16px; display: flex; justify-content: flex-end; }
</style>
