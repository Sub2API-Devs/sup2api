<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { CopyDocument, Delete, InfoFilled, Key, Plus } from '@element-plus/icons-vue'
import type { CreateApiKeyResult, ManagementApiKey } from '../api/types'
import { useHubKit } from '../kit'
import { formatDateTime } from '../utils/format'

const { keyPrefixes, client, adminApi, autoRefresh, keyTools, preferences } = useHubKit()
const { t } = preferences
const { maskApiKey, copyToClipboard } = keyTools
const { isViewer } = client.useCurrentUser()
const loading = ref(false)
const creating = ref(false)
const keys = ref<ManagementApiKey[]>([])

const createDialogVisible = ref(false)
const newKeyName = ref('')
const issuedKey = ref<CreateApiKeyResult | null>(null)

const currentHubOrigin = computed(() => window.location.origin)

async function loadKeys(silent = false) {
  if (!silent) loading.value = true
  try {
    const all = await adminApi.fetchManagementApiKeys(silent)
    keys.value = all.filter((k) => !k.kind || k.kind === 'admin')
  } catch {
    // Handled by apiRequest
  } finally {
    loading.value = false
  }
}

onMounted(() => {
  void loadKeys()
})

autoRefresh.useAutoRefreshSubscription(loadKeys)

function openCreateModal() {
  newKeyName.value = ''
  issuedKey.value = null
  createDialogVisible.value = true
}

// Forgets the plaintext key however the dialog is closed; the rest stays while it fades out.
watch(createDialogVisible, (visible) => {
  if (!visible && issuedKey.value) issuedKey.value = { ...issuedKey.value, api_key: '' }
})

async function handleCreate() {
  const name = newKeyName.value.trim()
  if (!name) {
    ElMessage.warning(t('apiKeys.nameRequiredWarn'))
    return
  }
  creating.value = true
  try {
    const res = await adminApi.createManagementApiKey(name)
    issuedKey.value = res
    ElMessage.success(t('apiKeys.issuedToast'))
    await loadKeys()
  } catch {
    // Handled by apiRequest
  } finally {
    creating.value = false
  }
}

const asKey = (row: unknown): ManagementApiKey => row as ManagementApiKey

const keyNameOf = (row: ManagementApiKey): string => row.name || t('common.unnamedKey')

const keyStatusLabel = (row: ManagementApiKey): string =>
  row.status === 'active' ? t('apiKeys.statusActive') : row.status || t('common.unknown')

async function handleRevoke(rawRow: unknown) {
  const row = asKey(rawRow)
  const ok = await ElMessageBox.confirm(
    t('apiKeys.revokeConfirmBody', {
      name: keyNameOf(row),
      masked: maskApiKey(row.api_key, row.key_prefix)
    }),
    t('apiKeys.revokeConfirmTitle'),
    { type: 'warning', confirmButtonText: t('apiKeys.revokeConfirmOk'), cancelButtonText: t('common.cancel') }
  ).catch(() => false)
  if (!ok) return

  try {
    await adminApi.deleteManagementApiKey(row.id)
    ElMessage.success(t('apiKeys.revokedToast'))
    await loadKeys()
  } catch {
    // Handled by apiRequest
  }
}
</script>

<template>
  <div>
    <div class="cxh-page-header">
      <div>
        <h2 class="cxh-page-title">{{ t('apiKeys.title') }}</h2>
        <p class="cxh-page-subtitle">
          {{ t('apiKeys.subtitle') }}
        </p>
      </div>
      <el-button type="primary" :icon="Plus" :disabled="isViewer" @click="openCreateModal">
        {{ t('apiKeys.createBtn') }}
      </el-button>
    </div>

    <el-card shadow="never" class="cxh-card cxh-hint-card">
      <div class="cxh-hint-header">
        <el-icon class="cxh-hint-icon" :size="18"><InfoFilled /></el-icon>
        <span>{{ t('apiKeys.guideHeader') }}</span>
      </div>
      <div class="cxh-hint-grid">
        <div class="cxh-hint-item">
          <div class="cxh-hint-step">{{ t('apiKeys.guideStep1') }}</div>
          <div class="cxh-origin-row">
            <code class="cxh-mono cxh-origin-code">{{ currentHubOrigin }}</code>
            <el-button
              size="small"
              link
              type="primary"
              :icon="CopyDocument"
              @click="copyToClipboard(currentHubOrigin, t('apiKeys.originCopyLabel'))"
            >
              {{ t('apiKeys.copyOriginBtn') }}
            </el-button>
          </div>
        </div>
        <div class="cxh-hint-item">
          <div class="cxh-hint-step">{{ t('apiKeys.guideStep2') }}</div>
          <div class="cxh-hint-desc">
            {{ t('apiKeys.guideStep2DescPrefix') }}<code>sup2api</code>{{ t('apiKeys.guideStep2DescMid1') }}<b>{{ t('apiKeys.guideStep2DescBold') }}</b>{{ t('apiKeys.guideStep2DescMid2') }}<code>{{ keyPrefixes.admin }}...</code>{{ t('apiKeys.guideStep2DescMid3') }}<code>{{ keyPrefixes.account }}...</code>{{ t('apiKeys.guideStep2DescSuffix') }}
          </div>
        </div>
      </div>
    </el-card>

    <el-card shadow="never" class="cxh-card">
      <el-table
        v-loading="loading"
        :data="keys"
        row-key="id"
        stripe
        :empty-text="t('apiKeys.emptyText')"
      >
        <el-table-column label="ID" width="64">
          <template #default="{ row }">
            <span class="cxh-mono cxh-muted-text">#{{ asKey(row).id }}</span>
          </template>
        </el-table-column>

        <el-table-column :label="t('apiKeys.colName')" min-width="140">
          <template #default="{ row }">{{ keyNameOf(asKey(row)) }}</template>
        </el-table-column>

        <el-table-column :label="t('apiKeys.colPrefix')" min-width="250">
          <template #default="{ row }">
            <div class="cxh-key-cell">
              <el-icon><Key /></el-icon>
              <code class="cxh-mono">{{ maskApiKey(asKey(row).api_key, asKey(row).key_prefix) }}</code>
              <el-button
                v-if="asKey(row).api_key"
                size="small"
                link
                type="primary"
                :icon="CopyDocument"
                @click="copyToClipboard(asKey(row).api_key, t('apiKeys.keyCopyLabel'))"
              >
                {{ t('common.copy') }}
              </el-button>
            </div>
          </template>
        </el-table-column>

        <el-table-column :label="t('apiKeys.colStatus')" width="96">
          <template #default="{ row }">
            <el-tag size="small" :type="asKey(row).status === 'active' ? 'success' : 'info'">
              {{ keyStatusLabel(asKey(row)) }}
            </el-tag>
          </template>
        </el-table-column>

        <el-table-column :label="t('apiKeys.colLastUsed')" width="135">
          <template #default="{ row }">
            <span class="cxh-muted-text">{{ formatDateTime(asKey(row).last_used_at) }}</span>
          </template>
        </el-table-column>

        <el-table-column :label="t('apiKeys.colCreatedAt')" width="135">
          <template #default="{ row }">
            <span class="cxh-muted-text">{{ formatDateTime(asKey(row).created_at) }}</span>
          </template>
        </el-table-column>

        <el-table-column :label="t('apiKeys.colActions')" width="96" fixed="right">
          <template #default="{ row }">
            <el-button
              size="small"
              type="danger"
              link
              :icon="Delete"
              :disabled="isViewer"
              @click="handleRevoke(row)"
            >
              {{ t('apiKeys.revokeBtn') }}
            </el-button>
          </template>
        </el-table-column>
      </el-table>
    </el-card>

    <el-dialog
      v-model="createDialogVisible"
      :title="issuedKey ? t('apiKeys.dialogTitleIssued') : t('apiKeys.dialogTitleCreate')"
      width="540px"
      destroy-on-close
      :close-on-click-modal="false"
    >
      <div v-if="issuedKey" class="cxh-issued-box">
        <div class="cxh-issued-title">
          {{ t('apiKeys.issuedNotice') }}
        </div>
        <div class="cxh-issued-row">
          <code class="cxh-mono cxh-issued-code">{{ issuedKey.api_key }}</code>
          <el-button
            type="primary"
            :icon="CopyDocument"
            @click="copyToClipboard(issuedKey.api_key, t('apiKeys.keyCopyLabel'))"
          >
            {{ t('apiKeys.copyKeyBtn') }}
          </el-button>
        </div>
      </div>

      <el-form v-else label-position="top" @submit.prevent="handleCreate">
        <el-form-item :label="t('apiKeys.nameFormLabel')" required>
          <el-input
            v-model="newKeyName"
            :placeholder="t('apiKeys.nameFormPlaceholder')"
            clearable
            @keyup.enter="handleCreate"
          />
        </el-form-item>
      </el-form>

      <template #footer>
        <template v-if="issuedKey">
          <el-button type="primary" @click="createDialogVisible = false">{{ t('common.copiedCloseBtn') }}</el-button>
        </template>
        <template v-else>
          <el-button @click="createDialogVisible = false">{{ t('common.cancel') }}</el-button>
          <el-button type="primary" :loading="creating" @click="handleCreate">{{ t('apiKeys.issueNowBtn') }}</el-button>
        </template>
      </template>
    </el-dialog>
  </div>
</template>

<style scoped>
.cxh-hint-card {
  margin-bottom: 16px;
  background: linear-gradient(180deg, var(--cxh-info-bg) 0%, var(--cxh-surface) 100%);
  border-color: var(--cxh-info-border);
}
.cxh-hint-header { display: flex; align-items: center; gap: 8px; font-size: 14px; font-weight: 600; color: var(--cxh-info-text); margin-bottom: 12px; }
.cxh-hint-icon { color: var(--cxh-accent-text); }
.cxh-hint-grid { display: grid; grid-template-columns: 1fr 1.5fr; gap: 16px; }
@media (max-width: 900px) { .cxh-hint-grid { grid-template-columns: 1fr; } }
.cxh-hint-item { padding: 10px 14px; background: var(--cxh-surface); border: 1px solid var(--cxh-info-border); border-radius: 8px; }
.cxh-hint-step { font-size: 12.5px; font-weight: 600; color: var(--cxh-text); margin-bottom: 6px; }
.cxh-origin-row { display: flex; align-items: center; gap: 10px; }
.cxh-origin-code { padding: 3px 8px; background: var(--cxh-code-bg); border: 1px solid var(--cxh-code-border); border-radius: 5px; font-size: 12.5px; color: var(--cxh-text); }
.cxh-hint-desc { font-size: 12px; color: var(--cxh-text-secondary); line-height: 1.55; }
.cxh-key-cell { display: flex; align-items: center; gap: 6px; font-size: 12.5px; }
.cxh-issued-box { padding: 14px; border-radius: 8px; background: var(--cxh-success-bg); border: 1px solid var(--cxh-success-border); }
.cxh-issued-title { font-size: 13px; font-weight: 600; color: var(--cxh-success-strong); margin-bottom: 10px; }
.cxh-issued-row { display: flex; align-items: center; gap: 10px; }
.cxh-issued-code {
  flex: 1;
  padding: 8px 10px;
  background: var(--cxh-surface);
  border: 1px solid var(--cxh-success-border);
  border-radius: 6px;
  font-size: 13px;
  word-break: break-all;
  user-select: all;
}
</style>
