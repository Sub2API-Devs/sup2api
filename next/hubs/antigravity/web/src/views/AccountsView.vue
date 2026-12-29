<script setup lang="ts">
import { computed, onMounted, reactive, ref, shallowRef } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { Plus, Refresh, Search } from '@element-plus/icons-vue'
import { AccountKeyResultBox } from '@subhub/web-kit'
import { checkAccountEgress, deleteAccount, refreshAccountUsage, rotateAccountKey } from '@/api/hub'
import type { HubAccount } from '@/api/types'
import AccountAuthDialog from '@/components/AccountAuthDialog.vue'
import AccountEditDialog from '@/components/AccountEditDialog.vue'
import AccountOverviewCards from '@/components/AccountOverviewCards.vue'
import AccountsTable from '@/components/AccountsTable.vue'
import AccountTestDialog from '@/components/AccountTestDialog.vue'
import { t, useAutoRefreshState, useAutoRefreshSubscription, useCurrentUser } from '@/kit'
import { createAccountsStore } from '@/stores/accounts'
import { ACCOUNT_STATUSES, PLAN_FILTERS, accountLabel, planTag, statusMeta } from '@/utils/format'

const { isViewer } = useCurrentUser()
const { loading, loadFailed, stats, accounts, total, filtered, filters, load, applyFilters } = createAccountsStore()
const { refreshIntervalSec } = useAutoRefreshState()

/** What is being typed. It filters nothing until it is submitted, so an automatic reload keeps the shown list. */
const searchInput = ref(filters.search)

function submitSearch() {
  filters.search = searchInput.value
  return applyFilters()
}

onMounted(() => void load())
useAutoRefreshSubscription(load)

/** The switch turns the page frame's interval on and off, starting with the slower one. */
const autoRefresh = computed({
  get: () => refreshIntervalSec.value > 0,
  set: (on) => {
    refreshIntervalSec.value = on ? 30 : 0
  }
})

const emptyText = computed(() => {
  if (loadFailed.value) return t('accounts.loadFailed')
  return filtered.value ? t('accounts.emptyFiltered') : t('accounts.emptyText')
})

const authVisible = ref(false)
const editVisible = ref(false)
const testVisible = ref(false)
const authTarget = shallowRef<HubAccount | null>(null)
const editTarget = shallowRef<HubAccount | null>(null)
const testTarget = shallowRef<HubAccount | null>(null)
const issuedKey = shallowRef<{ account: HubAccount; key: string } | null>(null)

function openAuth(row: HubAccount | null) {
  authTarget.value = row
  authVisible.value = true
}

function openEdit(row: HubAccount) {
  editTarget.value = row
  editVisible.value = true
}

function openTest(row: HubAccount) {
  testTarget.value = row
  testVisible.value = true
}

const busy = reactive(new Set<string>())

/** Runs a row action and reloads the list, also after a failure: it may have changed the account. */
async function runAction(name: string, row: HubAccount, action: () => Promise<void>) {
  const key = `${name}:${row.id}`
  if (busy.has(key)) return
  busy.add(key)
  try {
    await action()
  } catch {
    // Handled by apiRequest
  } finally {
    busy.delete(key)
    await load(true)
  }
}

function handleRefreshUsage(row: HubAccount) {
  return runAction('refresh-usage', row, async () => {
    await refreshAccountUsage(row.id)
    ElMessage.success(t('accounts.usageToast', { id: row.id }))
  })
}

function handleCheckEgress(row: HubAccount) {
  return runAction('check-egress', row, async () => {
    await checkAccountEgress(row.id)
    ElMessage.success(t('accounts.egressToast', { id: row.id }))
  })
}

async function confirm(title: string, body: string, ok: string): Promise<boolean> {
  try {
    await ElMessageBox.confirm(body, title, { type: 'warning', confirmButtonText: ok, cancelButtonText: t('common.cancel') })
    return true
  } catch {
    return false
  }
}

async function handleRotateKey(row: HubAccount) {
  const body = t('accounts.rotateBody', { id: row.id, name: accountLabel(row) })
  if (!(await confirm(t('accounts.rotateTitle'), body, t('accounts.rotateOk')))) return
  await runAction('rotate-key', row, async () => {
    issuedKey.value = { account: row, key: await rotateAccountKey(row.id) }
  })
}

async function handleDelete(row: HubAccount) {
  const body = t('accounts.deleteBody', { id: row.id, name: accountLabel(row) })
  if (!(await confirm(t('accounts.deleteTitle'), body, t('accounts.deleteOk')))) return
  await runAction('delete', row, async () => {
    await deleteAccount(row.id)
    ElMessage.success(t('accounts.deletedToast', { id: row.id }))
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
      <el-button type="primary" :icon="Plus" :disabled="isViewer" data-testid="btn-create" @click="openAuth(null)">
        {{ t('accounts.createBtn') }}
      </el-button>
    </div>

    <AccountOverviewCards :stats="stats" />

    <el-card shadow="never" class="cxh-card">
      <div class="agh-toolbar">
        <el-input
          v-model="searchInput"
          class="agh-search"
          :placeholder="t('accounts.searchPlaceholder')"
          :prefix-icon="Search"
          clearable
          data-testid="input-search"
          @clear="submitSearch"
          @keyup.enter="submitSearch"
        />
        <el-select
          v-model="filters.status"
          class="agh-filter"
          :aria-label="t('accounts.colStatus')"
          :empty-values="[null, undefined]"
          data-testid="select-status"
          @change="applyFilters"
        >
          <el-option :label="t('status.all')" value="" />
          <el-option v-for="value in ACCOUNT_STATUSES" :key="value" :label="statusMeta(value).label" :value="value" />
        </el-select>
        <el-select
          v-model="filters.plan_type"
          class="agh-filter"
          :aria-label="t('accounts.colAccount')"
          :empty-values="[null, undefined]"
          data-testid="select-plan"
          @change="applyFilters"
        >
          <el-option :label="t('accounts.allPlans')" value="" />
          <el-option v-for="plan in PLAN_FILTERS" :key="plan.value" :label="plan.label" :value="plan.value" />
        </el-select>
        <el-button type="primary" plain data-testid="btn-search" @click="submitSearch">{{ t('common.search') }}</el-button>
        <div class="agh-toolbar-end">
          <el-switch v-model="autoRefresh" :active-text="t('accounts.autoRefresh')" data-testid="switch-auto-refresh" />
          <el-button :icon="Refresh" :loading="loading" data-testid="btn-refresh" @click="load()">
            {{ t('accounts.refreshBtn') }}
          </el-button>
        </div>
      </div>

      <AccountsTable
        :accounts="accounts"
        :loading="loading"
        :empty-text="emptyText"
        :busy="busy"
        :readonly="isViewer"
        @test="openTest"
        @reauth="openAuth"
        @edit="openEdit"
        @refresh-usage="handleRefreshUsage"
        @check-egress="handleCheckEgress"
        @rotate-key="handleRotateKey"
        @delete="handleDelete"
      />

      <el-pagination
        v-model:current-page="filters.page"
        v-model:page-size="filters.page_size"
        class="agh-pagination"
        :page-sizes="[10, 20, 50, 100]"
        :total="total"
        layout="total, sizes, prev, pager, next"
        @current-change="load()"
        @size-change="applyFilters"
      />
    </el-card>

    <AccountAuthDialog v-model:visible="authVisible" :account="authTarget" @completed="load(true)" />
    <AccountEditDialog v-if="editTarget" v-model:visible="editVisible" :account="editTarget" @saved="load(true)" />
    <AccountTestDialog v-if="testTarget" v-model:visible="testVisible" :account="testTarget" @completed="load(true)" />

    <el-dialog
      :model-value="Boolean(issuedKey)"
      :title="t('accounts.rotateTitle')"
      width="min(560px, 94vw)"
      :close-on-click-modal="false"
      @update:model-value="issuedKey = null"
    >
      <AccountKeyResultBox
        v-if="issuedKey"
        :title="t('accounts.rotatedTitle')"
        :account="issuedKey.account"
        v-bind="planTag(issuedKey.account)"
        :account-api-key="issuedKey.key"
      />
      <template #footer>
        <el-button type="primary" @click="issuedKey = null">{{ t('common.copiedCloseBtn') }}</el-button>
      </template>
    </el-dialog>
  </div>
</template>

<style scoped>
.agh-toolbar { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; margin-bottom: 14px; }
.agh-search { width: 260px; }
.agh-filter { width: 170px; }
.agh-toolbar-end { display: flex; align-items: center; gap: 12px; margin-left: auto; }
.agh-pagination { margin-top: 16px; justify-content: flex-end; }
</style>
