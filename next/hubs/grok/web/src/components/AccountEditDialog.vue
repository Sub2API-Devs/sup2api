<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import { ElMessage } from 'element-plus'
import { ProxyTestBox } from '@subhub/web-kit'
import { testProxy, updateAccount } from '@/api/hub'
import type { GrokAccount, UpdateAccountPayload } from '@/api/types'
import { t } from '@/kit'
import { formatAccountLabel } from '@/utils/format'
import {
  agentIdError,
  baseUrlError,
  emptyIdentity,
  isEmptyIdentity,
  pickIdentity,
  sameIdentity,
  trimIdentity
} from '@/utils/identity'
import AgentIdInput from './AgentIdInput.vue'
import BaseUrlSelect from './BaseUrlSelect.vue'
import ClientIdentityFields from './ClientIdentityFields.vue'

const props = defineProps<{
  visible: boolean
  account: GrokAccount | null
}>()

const emit = defineEmits<{
  (e: 'update:visible', val: boolean): void
  (e: 'saved'): void
}>()

type ProxyMode = 'keep' | 'replace' | 'clear'

const saving = ref(false)
const form = reactive({
  name: '',
  proxyMode: 'keep' as ProxyMode,
  proxy_url: '',
  agent_id: '',
  base_url: '',
  identity: emptyIdentity()
})

watch(
  () => [props.visible, props.account] as const,
  ([visible, account]) => {
    if (!visible || !account) return
    Object.assign(form, {
      name: account.name,
      proxyMode: 'keep',
      proxy_url: '',
      agent_id: account.agent_id,
      base_url: account.base_url,
      identity: pickIdentity(account)
    })
  },
  { immediate: true }
)

const title = computed(() =>
  props.account ? t('accountEdit.title', { id: props.account.id, name: formatAccountLabel(props.account) }) : ''
)
const errors = computed(() => ({
  agent_id: agentIdError(form.agent_id, props.account?.agent_id),
  base_url: baseUrlError(form.base_url, props.account?.base_url)
}))

/** Only what was changed, so that saving never overwrites what another administrator did meanwhile. */
function buildPayload(account: GrokAccount): UpdateAccountPayload {
  const payload: UpdateAccountPayload = {}
  const name = form.name.trim()
  if (name !== account.name) payload.name = name
  if (form.proxyMode === 'replace') payload.proxy_url = form.proxy_url.trim()
  if (form.proxyMode === 'clear') payload.clear_proxy = true
  const agentId = form.agent_id.trim()
  if (agentId && agentId !== account.agent_id) payload.agent_id = agentId
  const baseUrl = form.base_url.trim()
  if (baseUrl !== account.base_url) payload.base_url = baseUrl
  const identity = trimIdentity(form.identity)
  if (!sameIdentity(identity, account)) {
    Object.assign(payload, isEmptyIdentity(identity) ? { clear_client_identity: true } : identity)
  }
  return payload
}

async function handleSave() {
  if (!props.account || errors.value.agent_id || errors.value.base_url) return
  if (form.proxyMode === 'replace' && !form.proxy_url.trim()) {
    ElMessage.warning(t('accountEdit.proxyRequired'))
    return
  }
  const payload = buildPayload(props.account)
  saving.value = true
  try {
    if (Object.keys(payload).length > 0) await updateAccount(props.account.id, payload)
    ElMessage.success(t('accountEdit.savedToast'))
    emit('saved')
    emit('update:visible', false)
  } catch {
    // Shown by apiRequest
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <el-dialog
    :model-value="visible"
    :title="title"
    width="660px"
    destroy-on-close
    @update:model-value="(v: boolean) => emit('update:visible', v)"
  >
    <el-form label-position="top" :disabled="saving" @submit.prevent>
      <el-form-item :label="t('account.nameLabel')">
        <el-input v-model="form.name" :placeholder="t('account.namePlaceholder')" data-testid="edit-name" clearable />
      </el-form-item>

      <el-form-item :label="t('account.proxyLabel')">
        <div class="cxh-proxy-box">
          <div class="cxh-proxy-current">
            {{ t('accountEdit.currentProxy') }}
            <code class="cxh-mono">{{ account?.proxy_display || t('common.directUnset') }}</code>
          </div>
          <el-radio-group v-model="form.proxyMode" size="small" data-testid="edit-proxy-mode">
            <el-radio-button value="keep">{{ t('accountEdit.proxyKeep') }}</el-radio-button>
            <el-radio-button value="replace">{{ t('accountEdit.proxyReplace') }}</el-radio-button>
            <el-radio-button value="clear">{{ t('accountEdit.proxyClear') }}</el-radio-button>
          </el-radio-group>
          <el-input
            v-if="form.proxyMode === 'replace'"
            v-model="form.proxy_url"
            class="cxh-proxy-input"
            :placeholder="t('account.proxyPlaceholder')"
            data-testid="edit-proxy-url"
            clearable
          />
          <ProxyTestBox
            :proxy-url="form.proxyMode === 'replace' ? form.proxy_url : ''"
            :account-id="account?.id"
            :has-saved-proxy="form.proxyMode === 'keep' && Boolean(account?.proxy_display)"
            :clear-proxy="form.proxyMode === 'clear'"
            :test-fn="testProxy"
            :disabled="saving"
          />
        </div>
      </el-form-item>

      <el-form-item :label="t('account.agentIdLabel')" :error="errors.agent_id">
        <AgentIdInput v-model="form.agent_id" :placeholder="account?.agent_id" />
        <div class="cxh-field-hint">{{ t('accountEdit.agentIdHint') }}</div>
      </el-form-item>

      <el-form-item :label="t('account.baseUrlLabel')" :error="errors.base_url">
        <BaseUrlSelect v-model="form.base_url" :placeholder="t('common.followGlobal')" clearable />
      </el-form-item>

      <el-form-item :label="t('identity.label')">
        <ClientIdentityFields v-model="form.identity" inherit-from="global" />
      </el-form-item>
    </el-form>

    <template #footer>
      <el-button @click="emit('update:visible', false)">{{ t('common.cancel') }}</el-button>
      <el-button
        type="primary"
        :loading="saving"
        :disabled="Boolean(errors.agent_id || errors.base_url)"
        data-testid="btn-save-account"
        @click="handleSave"
      >
        {{ t('common.save') }}
      </el-button>
    </template>
  </el-dialog>
</template>

<style scoped>
.cxh-proxy-box { width: 100%; padding: 10px 12px; border-radius: 8px; background: var(--cxh-code-bg); border: 1px solid var(--cxh-code-border); }
.cxh-proxy-current { margin-bottom: 8px; font-size: 12px; color: var(--cxh-text-secondary); }
.cxh-proxy-input { margin-top: 8px; }
.cxh-field-hint { margin-top: 4px; font-size: 12px; line-height: 1.5; color: var(--cxh-muted); }
</style>
