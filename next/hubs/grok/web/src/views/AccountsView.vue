<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { Connection, Plus, Refresh, Search } from '@element-plus/icons-vue'
import { AccountKeyResultBox } from '@subhub/web-kit'
import { deleteAccount, refreshAccountUsage, testAccount } from '@/api/hub'
import type { GrokAccount } from '@/api/types'
import AccountAuthDialog from '@/components/AccountAuthDialog.vue'
import AccountEditDialog from '@/components/AccountEditDialog.vue'
import AccountModelTestDialog from '@/components/AccountModelTestDialog.vue'
import AccountOverviewCards from '@/components/AccountOverviewCards.vue'
import AccountsTable from '@/components/AccountsTable.vue'
import { copyToClipboard, localizeBilingualMessage, t, useAutoRefreshSubscription, useCurrentUser } from '@/kit'
import { createHubStore } from '@/stores/hub'
import { ACCOUNT_STATUSES, PLAN_TYPES, formatAccountLabel, formatStatusMeta, planTagProps } from '@/utils/format'
import { DEFAULT_TEST_MODEL } from '@/utils/models'
import { runPool } from '@/utils/pool'

const REFRESH_CONCURRENCY = 5

const { isViewer } = useCurrentUser()
const {
  loading,
  stats,
  filters,
  accounts,
  total,
  filtered,
  busyMap,
  keyDialog,
  loadDashboard,
  applyFilterChange,
  withBusy,
  closeKeyDialog,
  revealKey,
  showKey,
  rotateKey
} = createHubStore()

const statusOptions = computed(() => [
  { value: 'all', label: t('status.all') },
  ...ACCOUNT_STATUSES.map((value) => ({ value, label: formatStatusMeta(value).label }))
])

/** Each dialog and the account it was opened for; null adds an account or tests several. */
const authDialog = reactive({ visible: false, account: null as GrokAccount | null })
const editDialog = reactive({ visible: false, account: null as GrokAccount | null })
const testDialog = reactive({ visible: false, account: null as GrokAccount | null })
const open = (dialog: typeof authDialog, account: GrokAccount | null) => Object.assign(dialog, { visible: true, account })

/** What is being typed. It filters once submitted, so that a refresh meanwhile loads the list that is shown. */
const searchInput = ref(filters.search)

function applySearch() {
  filters.search = searchInput.value
  return applyFilterChange()
}

onMounted(() => void loadDashboard())
useAutoRefreshSubscription(loadDashboard)
const reload = () => loadDashboard(true)

/** Runs an action whose failure apiRequest has already shown. */
async function attempt(task: () => Promise<unknown>): Promise<void> {
  try {
    await task()
  } catch {
    // Shown by apiRequest
  }
}

const nameParams = (row: GrokAccount) => ({ id: row.id, name: formatAccountLabel(row) })

function confirmAction(body: string, title: string, confirmButtonText: string, type: 'warning' | 'error'): Promise<boolean> {
  return ElMessageBox.confirm(body, title, { type, confirmButtonText, cancelButtonText: t('common.cancel') }).then(
    () => true,
    () => false
  )
}

const batchRefreshing = ref(false)

async function handleBatchRefresh() {
  batchRefreshing.value = true
  let count = 0
  let failed = 0
  try {
    await runPool(accounts.value, REFRESH_CONCURRENCY, async ({ id }) => {
      await refreshAccountUsage(id, true).then(
        () => (count += 1),
        () => (failed += 1)
      )
    })
    await reload()
  } finally {
    batchRefreshing.value = false
  }
  if (failed > 0) ElMessage.warning(t('accounts.batchRefreshedPartial', { count, failed }))
  else ElMessage.success(t('accounts.batchRefreshed', { count }))
}

async function handleQuickTest(row: GrokAccount) {
  await attempt(async () => {
    const res = await withBusy('test', row.id, () => testAccount(row.id, { model: DEFAULT_TEST_MODEL }))
    const detail = [
      res.response_model || res.model,
      res.latency_ms === undefined ? '' : `${res.latency_ms} ms`,
      res.output_text || localizeBilingualMessage(res.message) || res.error_code
    ]
    const params = { id: row.id, detail: detail.filter(Boolean).join(' · ') }
    if (res.ok) ElMessage.success(t('accounts.quickTestOk', params))
    else ElMessage.warning(t('accounts.quickTestFailed', params))
  })
  await reload()
}

async function handleRefreshUsage(row: GrokAccount) {
  await attempt(async () => {
    await withBusy('usage', row.id, () => refreshAccountUsage(row.id))
    ElMessage.success(t('accounts.usageRefreshed', { id: row.id }))
  })
  // A failure can change the account's status too, such as a rejected token.
  await reload()
}

const handleCopyKey = (row: GrokAccount) =>
  attempt(async () => copyToClipboard(await revealKey(row), t('accountKey.copyAccountKeyToastLabel')))

async function handleRotateKey(row: GrokAccount) {
  const confirmed = await confirmAction(
    t('accounts.rotateConfirm', nameParams(row)),
    t('accounts.rotateTitle'),
    t('accounts.rotateOk'),
    'warning'
  )
  if (confirmed) await attempt(() => rotateKey(row))
}

async function handleDelete(row: GrokAccount) {
  const confirmed = await confirmAction(
    t('accounts.deleteConfirm', nameParams(row)),
    t('accounts.deleteTitle'),
    t('accounts.deleteOk'),
    'error'
  )
  if (!confirmed) return
  await attempt(async () => {
    await deleteAccount(row.id)
    ElMessage.success(t('accounts.deleted', { id: row.id }))
    await reload()
  })
}
</script>

<template>
  <div>
    <div class="cxh-page-header">
      <div>
        <h2 class="cxh-page-title">{{ t('accounts.title') }}</h2>
        <p class="cxh-page-subtitle">{{ t('accounts.subtitle') }}</p>
      </div>
      <div>
        <el-button :icon="Connection" :disabled="isViewer" data-testid="btn-batch-test" @click="open(testDialog, null)">
          {{ t('accounts.batchTestBtn') }}
        </el-button>
        <el-button :icon="Refresh" :loading="batchRefreshing" :disabled="isViewer" data-testid="btn-batch-refresh" @click="handleBatchRefresh">
          {{ t('accounts.batchRefreshBtn') }}
        </el-button>
        <el-button type="primary" :icon="Plus" :disabled="isViewer" data-testid="btn-create" @click="open(authDialog, null)">
          {{ t('accounts.createBtn') }}
        </el-button>
      </div>
    </div>

    <AccountOverviewCards :stats="stats" :loading="loading" />

    <el-card shadow="never" class="cxh-card">
      <div class="cxh-toolbar">
        <el-input
          v-model="searchInput"
          :placeholder="t('accounts.searchPlaceholder')"
          :prefix-icon="Search"
          clearable
          style="width: 310px"
          data-testid="filter-search"
          @clear="applySearch"
          @keyup.enter="applySearch"
        />
        <el-select v-model="filters.status" style="width: 150px" data-testid="filter-status" @change="applyFilterChange">
          <el-option v-for="opt in statusOptions" :key="opt.value" :label="opt.label" :value="opt.value" />
        </el-select>
        <el-select v-model="filters.plan_type" style="width: 170px" data-testid="filter-plan" @change="applyFilterChange">
          <el-option :label="t('accounts.allPlans')" value="all" />
          <el-option v-for="plan in PLAN_TYPES" :key="plan" :label="plan" :value="plan" />
        </el-select>
        <el-button type="primary" plain data-testid="btn-search" @click="applySearch">{{ t('common.search') }}</el-button>
      </div>

      <AccountsTable
        :accounts="accounts"
        :loading="loading"
        :busy-map="busyMap"
        :readonly="isViewer"
        :filtered="filtered"
        @test="handleQuickTest"
        @test-model="(row: GrokAccount) => open(testDialog, row)"
        @refresh-usage="handleRefreshUsage"
        @reauth="(row: GrokAccount) => open(authDialog, row)"
        @copy-key="handleCopyKey"
        @show-key="(row: GrokAccount) => attempt(() => showKey(row))"
        @rotate-key="handleRotateKey"
        @edit="(row: GrokAccount) => open(editDialog, row)"
        @delete="handleDelete"
      />

      <div class="cxh-pagination">
        <el-pagination
          v-model:current-page="filters.page"
          v-model:page-size="filters.page_size"
          :page-sizes="[10, 20, 50, 100]"
          :total="total"
          layout="total, sizes, prev, pager, next"
          @current-change="() => loadDashboard()"
          @size-change="applyFilterChange"
        />
      </div>
    </el-card>

    <AccountAuthDialog v-model:visible="authDialog.visible" :reauth-account="authDialog.account" @completed="reload" />
    <AccountEditDialog v-model:visible="editDialog.visible" :account="editDialog.account" @saved="reload" />
    <AccountModelTestDialog
      v-model:visible="testDialog.visible"
      :account="testDialog.account"
      :accounts="accounts"
      @completed="reload"
    />

    <el-dialog
      :model-value="keyDialog.visible"
      :title="t('accountKey.accountKeyBoxLabel')"
      width="600px"
      @update:model-value="closeKeyDialog"
    >
      <AccountKeyResultBox
        :title="keyDialog.rotated ? t('accounts.rotatedTitle') : t('accounts.revealedTitle')"
        :account="keyDialog.account"
        v-bind="planTagProps(keyDialog.account?.plan_type)"
        :account-api-key="keyDialog.apiKey"
      />
      <template #footer>
        <el-button type="primary" @click="closeKeyDialog">{{ t('common.copiedCloseBtn') }}</el-button>
      </template>
    </el-dialog>
  </div>
</template>

<style scoped>
.cxh-toolbar { display: flex; align-items: center; gap: 10px; margin-bottom: 14px; flex-wrap: wrap; }
.cxh-pagination { margin-top: 16px; display: flex; justify-content: flex-end; }
</style>
