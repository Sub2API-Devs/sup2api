<script setup lang="ts">
import { reactive, ref, watch } from 'vue'
import { ElMessage } from 'element-plus'
import { updateAccount } from '@/api/hub'
import type { AutoMode, GptAccount, ThresholdDir, UpdateAccountPayload } from '@/api/types'
import ClientIdentityFields from './ClientIdentityFields.vue'

const props = defineProps<{
  visible: boolean
  account: GptAccount | null
}>()

const emit = defineEmits<{
  (e: 'update:visible', val: boolean): void
  (e: 'saved', acc: GptAccount): void
}>()

type ProxyEditMode = 'keep' | 'replace' | 'clear'

const saving = ref(false)
const proxyMode = ref<ProxyEditMode>('keep')

const form = reactive({
  name: '',
  status: 'active',
  proxy_url: '',
  originator: '',
  user_agent: '',
  auto_reset_mode: 'inherit' as AutoMode,
  auto_reset_threshold_dir: '' as ThresholdDir | '',
  auto_reset_days: null as number | null,
  auto_credits_mode: 'inherit' as AutoMode
})

watch(
  () => [props.visible, props.account] as const,
  ([vis, acc]) => {
    if (!vis || !acc) return
    form.name = acc.name
    form.status = acc.status || 'active'
    form.proxy_url = ''
    form.originator = acc.originator || ''
    form.user_agent = acc.user_agent || ''
    form.auto_reset_mode = acc.auto_reset_mode || 'inherit'
    form.auto_reset_threshold_dir = acc.auto_reset_threshold_dir || ''
    form.auto_reset_days =
      typeof acc.auto_reset_days === 'number' && Number.isFinite(acc.auto_reset_days)
        ? acc.auto_reset_days
        : null
    form.auto_credits_mode = acc.auto_credits_mode || 'inherit'
    proxyMode.value = 'keep'
  },
  { immediate: true }
)

async function handleSave() {
  if (!props.account) return
  if (proxyMode.value === 'replace' && !form.proxy_url.trim()) {
    ElMessage.warning('请输入新的代理地址，或选择清除代理改为直连')
    return
  }

  const payload: UpdateAccountPayload = {
    name: form.name.trim(),
    status: form.status,
    originator: form.originator.trim(),
    user_agent: form.user_agent.trim(),
    auto_reset_mode: form.auto_reset_mode,
    auto_credits_mode: form.auto_credits_mode
  }
  if (form.auto_reset_mode !== 'off') {
    payload.auto_reset_threshold_dir = form.auto_reset_threshold_dir
    payload.auto_reset_days =
      typeof form.auto_reset_days === 'number' && Number.isFinite(form.auto_reset_days)
        ? form.auto_reset_days
        : null
  }
  if (proxyMode.value === 'replace') {
    payload.proxy_url = form.proxy_url.trim()
  } else if (proxyMode.value === 'clear') {
    payload.proxy_url = ''
  }

  saving.value = true
  try {
    const updated = await updateAccount(props.account.id, payload)
    ElMessage.success('账号配置已更新')
    emit('saved', updated)
    emit('update:visible', false)
  } catch {
    // Error message handled by client
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <el-dialog
    :model-value="visible"
    :title="account ? `编辑账号配置 · #${account.id} (${account.email || account.name})` : '编辑账号配置'"
    width="620px"
    destroy-on-close
    @update:model-value="(v: boolean) => emit('update:visible', v)"
  >
    <el-form label-position="top" :model="form">
      <div class="cxh-two-col">
        <el-form-item label="账号名称">
          <el-input v-model="form.name" placeholder="留空默认使用邮箱" clearable />
        </el-form-item>

        <el-form-item label="账号状态">
          <el-select v-model="form.status" style="width: 100%">
            <el-option label="启用 (active)" value="active" />
            <el-option label="已禁用 (disabled)" value="disabled" />
            <el-option label="限流中 (rate_limited)" value="rate_limited" />
            <el-option label="凭证失效 (auth_expired)" value="auth_expired" />
            <el-option label="异常 (error)" value="error" />
          </el-select>
        </el-form-item>
      </div>

      <el-form-item label="住宅出口代理 (proxy_url)">
        <div class="cxh-proxy-edit-box">
          <div class="cxh-current-proxy">
            当前生效：
            <code class="cxh-mono">{{ account?.proxy_display || '直连（未配置代理）' }}</code>
          </div>
          <el-radio-group v-model="proxyMode" size="small">
            <el-radio-button value="keep">保持当前代理</el-radio-button>
            <el-radio-button value="replace">更换代理串</el-radio-button>
            <el-radio-button value="clear">改为直连</el-radio-button>
          </el-radio-group>
          <el-input
            v-if="proxyMode === 'replace'"
            v-model="form.proxy_url"
            class="cxh-mt-8"
            placeholder="例如 https://user:pass@ip:port 或 socks5://user:pass@ip:port"
            clearable
          />
        </div>
      </el-form-item>

      <el-form-item label="客户端身份预设 (0.180.0)">
        <ClientIdentityFields
          v-model:originator="form.originator"
          v-model:user-agent="form.user_agent"
          :allow-inherit="true"
        />
      </el-form-item>

      <div class="cxh-two-col">
        <el-form-item label="自动使用官方重置卡">
          <el-radio-group v-model="form.auto_reset_mode" size="small">
            <el-radio-button value="inherit">跟随全局</el-radio-button>
            <el-radio-button value="on">开启</el-radio-button>
            <el-radio-button value="off">关闭</el-radio-button>
          </el-radio-group>
        </el-form-item>

        <el-form-item label="自动使用积分 (Credits)">
          <el-radio-group v-model="form.auto_credits_mode" size="small">
            <el-radio-button value="inherit">跟随全局</el-radio-button>
            <el-radio-button value="on">开启</el-radio-button>
            <el-radio-button value="off">关闭</el-radio-button>
          </el-radio-group>
        </el-form-item>
      </div>

      <el-form-item
        v-if="form.auto_reset_mode !== 'off'"
        label="单账号重置卡触发阈值覆盖（可选，留空跟随全局）"
      >
        <div class="cxh-proxy-edit-box cxh-reset-override-row">
          <el-select
            v-model="form.auto_reset_threshold_dir"
            placeholder="方向（跟随全局）"
            style="width: 155px"
          >
            <el-option label="跟随全局方向" value="" />
            <el-option label="剩余 ≥ (gte)" value="gte" />
            <el-option label="剩余 ≤ (lte)" value="lte" />
          </el-select>
          <el-input-number
            v-model="form.auto_reset_days"
            :min="0"
            :max="7"
            :step="0.5"
            :precision="1"
            placeholder="跟随全局"
          />
          <span class="cxh-override-unit">天 (0 ~ 7)</span>
          <el-button
            v-if="form.auto_reset_days !== null"
            size="small"
            link
            type="primary"
            @click="form.auto_reset_days = null"
          >
            恢复全局天数
          </el-button>
        </div>
      </el-form-item>
    </el-form>

    <template #footer>
      <el-button @click="emit('update:visible', false)">取消</el-button>
      <el-button type="primary" :loading="saving" @click="handleSave">保存配置</el-button>
    </template>
  </el-dialog>
</template>

<style scoped>
.cxh-two-col {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 16px;
}

.cxh-proxy-edit-box {
  width: 100%;
  padding: 10px 12px;
  border-radius: 8px;
  background: #f8fafc;
  border: 1px solid #e2e8f0;
}

.cxh-current-proxy {
  font-size: 12px;
  color: #475569;
  margin-bottom: 8px;
}

.cxh-mt-8 {
  margin-top: 8px;
}

.cxh-reset-override-row {
  display: flex;
  align-items: center;
  gap: 10px;
  flex-wrap: wrap;
}

.cxh-override-unit {
  font-size: 12px;
  color: #64748b;
}
</style>
