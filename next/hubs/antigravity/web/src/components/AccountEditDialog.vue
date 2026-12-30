<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import { ElMessage } from 'element-plus'
import { ProxyTestBox } from '@subhub/web-kit'
import { testProxy, updateAccount } from '@/api/hub'
import type { HubAccount, UpdateAccountPayload } from '@/api/types'
import { t } from '@/kit'
import { accountLabel } from '@/utils/format'
import ProxyField from './ProxyField.vue'

const visible = defineModel<boolean>('visible', { required: true })
const props = defineProps<{ account: HubAccount }>()
const emit = defineEmits<{ (e: 'saved'): void }>()

type ProxyMode = 'keep' | 'replace' | 'clear'

const saving = ref(false)
const form = reactive({ name: '', proxy: '', mode: 'keep' as ProxyMode })
const title = computed(() => t('edit.title', { id: props.account.id, name: accountLabel(props.account) }))

watch(visible, (shown) => shown && Object.assign(form, { name: props.account.name, proxy: '', mode: 'keep' }), {
  immediate: true
})

async function handleSave() {
  const proxy = form.proxy.trim()
  if (form.mode === 'replace' && !proxy) {
    ElMessage.warning(t('edit.proxyRequired'))
    return
  }
  // Only what was changed, so that saving never overwrites what another administrator did meanwhile.
  const payload: UpdateAccountPayload = {}
  const name = form.name.trim()
  if (name !== props.account.name) payload.name = name
  if (form.mode === 'replace') payload.proxy_url = proxy
  if (form.mode === 'clear') payload.clear_proxy = true

  saving.value = true
  try {
    if (Object.keys(payload).length > 0) await updateAccount(props.account.id, payload)
    ElMessage.success(t('edit.savedToast'))
    visible.value = false
    emit('saved')
  } catch {
    // Handled by apiRequest
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <el-dialog v-model="visible" :title="title" width="min(620px, 94vw)" destroy-on-close>
    <el-form label-position="top" @submit.prevent>
      <el-form-item :label="t('edit.nameLabel')">
        <el-input v-model="form.name" clearable data-testid="input-edit-name" />
      </el-form-item>
      <el-form-item :label="t('edit.proxyLabel')">
        <div class="agh-edit-proxy">
          <div class="cxh-muted-text">
            {{ t('edit.currentProxy') }}<code class="cxh-mono">{{ account.has_proxy ? account.proxy_display : t('common.directUnset') }}</code>
          </div>
          <el-radio-group v-model="form.mode">
            <el-radio-button value="keep">{{ t('edit.keep') }}</el-radio-button>
            <el-radio-button value="replace">{{ t('edit.replace') }}</el-radio-button>
            <el-radio-button value="clear" :disabled="!account.has_proxy">{{ t('edit.clear') }}</el-radio-button>
          </el-radio-group>
          <ProxyField
            v-if="form.mode === 'replace'"
            v-model="form.proxy"
            :placeholder="t('auth.proxyPlaceholder')"
          />
          <ProxyTestBox
            v-else
            :account-id="account.id"
            :has-saved-proxy="account.has_proxy"
            :clear-proxy="form.mode === 'clear'"
            :test-fn="testProxy"
          />
          <div v-if="form.mode !== 'keep'" class="cxh-muted-text">{{ t('edit.changeHint') }}</div>
        </div>
      </el-form-item>
    </el-form>
    <template #footer>
      <el-button @click="visible = false">{{ t('common.cancel') }}</el-button>
      <el-button type="primary" :loading="saving" data-testid="btn-edit-save" @click="handleSave">{{ t('common.save') }}</el-button>
    </template>
  </el-dialog>
</template>

<style scoped>
.agh-edit-proxy { display: flex; flex-direction: column; align-items: flex-start; gap: 8px; width: 100%; }
</style>
