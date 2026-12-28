<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { CopyDocument, Delete, InfoFilled, Key, Plus } from '@element-plus/icons-vue'
import {
  createManagementApiKey,
  deleteManagementApiKey,
  fetchManagementApiKeys
} from '@/api/hub'
import { useCurrentUser } from '@/api/client'
import type { CreateApiKeyResult, ManagementApiKey } from '@/api/types'
import { useAutoRefreshSubscription } from '@/composables/useAutoRefresh'
import { copyToClipboard, formatDateTime, maskApiKey } from '@/utils/format'

const { isViewer } = useCurrentUser()
const loading = ref(false)
const creating = ref(false)
const keys = ref<ManagementApiKey[]>([])

const createDialogVisible = ref(false)
const newKeyName = ref('')
const issuedKey = ref<CreateApiKeyResult | null>(null)

const currentHubOrigin = computed(() => window.location.origin)

async function loadKeys() {
  loading.value = true
  try {
    const all = await fetchManagementApiKeys()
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

useAutoRefreshSubscription(() => loadKeys())

function openCreateModal() {
  newKeyName.value = ''
  issuedKey.value = null
  createDialogVisible.value = true
}

async function handleCreate() {
  const name = newKeyName.value.trim()
  if (!name) {
    ElMessage.warning('请输入管理 API Key 名称（例如 sup2api-prod）')
    return
  }
  creating.value = true
  try {
    const res = await createManagementApiKey(name)
    issuedKey.value = res
    ElMessage.success('管理 API Key 已签发')
    await loadKeys()
  } catch {
    // Handled by apiRequest
  } finally {
    creating.value = false
  }
}

const asKey = (row: unknown): ManagementApiKey => row as ManagementApiKey

async function handleRevoke(rawRow: unknown) {
  const row = asKey(rawRow)
  const ok = await ElMessageBox.confirm(
    `吊销管理密钥「${row.name}」(${maskApiKey(row.api_key, row.key_prefix)}) 后，使用该密钥的 sup2api 节点将无法调用建号与汇总管理接口。确定吊销？`,
    '吊销管理 API Key',
    { type: 'warning', confirmButtonText: '确认吊销', cancelButtonText: '取消' }
  ).catch(() => false)
  if (!ok) return

  try {
    await deleteManagementApiKey(row.id)
    ElMessage.success('管理 API Key 已吊销')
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
        <h2 class="cxh-page-title">管理 API Key</h2>
        <p class="cxh-page-subtitle">
          签发全局管理密钥（cxh_adm_...），供 sup2api Codex 插件发起 OAuth / 设备码建号、账号同步与配额汇总
        </p>
      </div>
      <el-button type="primary" :icon="Plus" :disabled="isViewer" @click="openCreateModal">
        + 创建管理 API Key
      </el-button>
    </div>

    <el-card shadow="never" class="cxh-card cxh-hint-card">
      <div class="cxh-hint-header">
        <el-icon class="cxh-hint-icon" :size="18"><InfoFilled /></el-icon>
        <span>如何接入 sup2api 瘦身版 Codex 插件（双层密钥隔离）</span>
      </div>
      <div class="cxh-hint-grid">
        <div class="cxh-hint-item">
          <div class="cxh-hint-step">1. 配置 Hub 服务地址 (hub_base_url)</div>
          <div class="cxh-origin-row">
            <code class="cxh-mono cxh-origin-code">{{ currentHubOrigin }}</code>
            <el-button
              size="small"
              link
              type="primary"
              :icon="CopyDocument"
              @click="copyToClipboard(currentHubOrigin, 'Hub 服务地址')"
            >
              复制地址
            </el-button>
          </div>
        </div>
        <div class="cxh-hint-item">
          <div class="cxh-hint-step">2. 填入全局管理 Key (hub_api_key)</div>
          <div class="cxh-hint-desc">
            在 <code>sup2api</code> 控制台 → 插件 → <b>Codex 插件设置</b> 中填入本页创建的 <code>cxh_adm_...</code> 密钥；单个账号调用与网关转发则使用「账号状态大盘」中各号专属的 <code>cxh_ak_...</code>。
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
        empty-text="暂无全局管理 API Key，请点击右上角「+ 创建管理 API Key」"
      >
        <el-table-column label="ID" width="80">
          <template #default="{ row }">
            <span class="cxh-mono cxh-muted-text">#{{ asKey(row).id }}</span>
          </template>
        </el-table-column>

        <el-table-column prop="name" label="密钥名称 / 用途" min-width="180" />

        <el-table-column label="密钥前缀 (cxh_adm_...)" min-width="230">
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
                @click="copyToClipboard(asKey(row).api_key, '管理 API Key')"
              >
                复制
              </el-button>
            </div>
          </template>
        </el-table-column>

        <el-table-column label="状态" width="110">
          <template #default="{ row }">
            <el-tag size="small" :type="asKey(row).status === 'active' ? 'success' : 'info'">
              {{ asKey(row).status === 'active' ? '生效中' : asKey(row).status }}
            </el-tag>
          </template>
        </el-table-column>

        <el-table-column label="最近使用" width="175">
          <template #default="{ row }">
            <span class="cxh-muted-text">{{ formatDateTime(asKey(row).last_used_at) }}</span>
          </template>
        </el-table-column>

        <el-table-column label="创建时间" width="175">
          <template #default="{ row }">
            <span class="cxh-muted-text">{{ formatDateTime(asKey(row).created_at) }}</span>
          </template>
        </el-table-column>

        <el-table-column label="操作" width="110" fixed="right">
          <template #default="{ row }">
            <el-button
              size="small"
              type="danger"
              link
              :icon="Delete"
              :disabled="isViewer"
              @click="handleRevoke(row)"
            >
              吊销
            </el-button>
          </template>
        </el-table-column>
      </el-table>
    </el-card>

    <el-dialog
      v-model="createDialogVisible"
      :title="issuedKey ? '管理 API Key 已创建' : '创建管理 API Key'"
      width="540px"
      destroy-on-close
    >
      <div v-if="issuedKey" class="cxh-issued-box">
        <div class="cxh-issued-title">
          请立即复制并妥善保存完整管理密钥（关闭后列表中仅展示前缀）：
        </div>
        <div class="cxh-issued-row">
          <code class="cxh-mono cxh-issued-code">{{ issuedKey.api_key }}</code>
          <el-button
            type="primary"
            :icon="CopyDocument"
            @click="copyToClipboard(issuedKey.api_key, '管理 API Key')"
          >
            复制密钥
          </el-button>
        </div>
      </div>

      <el-form v-else label-position="top" @submit.prevent="handleCreate">
        <el-form-item label="密钥名称（建议标注所属集群或节点用途）" required>
          <el-input
            v-model="newKeyName"
            placeholder="例如 sup2api-main-cluster"
            clearable
            @keyup.enter="handleCreate"
          />
        </el-form-item>
      </el-form>

      <template #footer>
        <template v-if="issuedKey">
          <el-button type="primary" @click="createDialogVisible = false">我已复制，关闭</el-button>
        </template>
        <template v-else>
          <el-button @click="createDialogVisible = false">取消</el-button>
          <el-button type="primary" :loading="creating" @click="handleCreate">立即签发</el-button>
        </template>
      </template>
    </el-dialog>
  </div>
</template>

<style scoped>
.cxh-hint-card {
  margin-bottom: 16px;
  background: linear-gradient(180deg, #eff6ff 0%, #ffffff 100%);
  border-color: #bfdbfe;
}
.cxh-hint-header { display: flex; align-items: center; gap: 8px; font-size: 14px; font-weight: 600; color: #1e3a8a; margin-bottom: 12px; }
.cxh-hint-icon { color: #2563eb; }
.cxh-hint-grid { display: grid; grid-template-columns: 1fr 1.5fr; gap: 16px; }
@media (max-width: 900px) { .cxh-hint-grid { grid-template-columns: 1fr; } }
.cxh-hint-item { padding: 10px 14px; background: #ffffff; border: 1px solid #dbeafe; border-radius: 8px; }
.cxh-hint-step { font-size: 12.5px; font-weight: 600; color: #1e293b; margin-bottom: 6px; }
.cxh-origin-row { display: flex; align-items: center; gap: 10px; }
.cxh-origin-code { padding: 3px 8px; background: #f8fafc; border: 1px solid #e2e8f0; border-radius: 5px; font-size: 12.5px; color: #0f172a; }
.cxh-hint-desc { font-size: 12px; color: #475569; line-height: 1.55; }
.cxh-key-cell { display: flex; align-items: center; gap: 6px; font-size: 12.5px; }
.cxh-issued-box { padding: 14px; border-radius: 8px; background: #f0fdf4; border: 1px solid #bbf7d0; }
.cxh-issued-title { font-size: 13px; font-weight: 600; color: #14532d; margin-bottom: 10px; }
.cxh-issued-row { display: flex; align-items: center; gap: 10px; }
.cxh-issued-code {
  flex: 1;
  padding: 8px 10px;
  background: #ffffff;
  border: 1px solid #dcfce7;
  border-radius: 6px;
  font-size: 13px;
  word-break: break-all;
  user-select: all;
}
</style>
