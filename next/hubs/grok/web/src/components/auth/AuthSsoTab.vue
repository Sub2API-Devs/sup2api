<script setup lang="ts">
import { ref } from 'vue'
import { ElMessage } from 'element-plus'
import { convertSso } from '@/api/hub'
import type { AuthCommonFields, AuthCompleteResult } from '@/api/types'
import { t } from '@/kit'

const props = defineProps<{
  commonFields: AuthCommonFields
  disabled?: boolean
}>()
const emit = defineEmits<{ (e: 'completed', res: AuthCompleteResult): void }>()

const cookie = ref('')
const converting = ref(false)

async function handleConvert() {
  const ssoToken = cookie.value.trim()
  if (!ssoToken) return
  converting.value = true
  try {
    const res = await convertSso({ ...props.commonFields, sso_token: ssoToken })
    cookie.value = ''
    ElMessage.success(t('authDialog.authorizedToast'))
    emit('completed', res)
  } catch {
    // Shown by apiRequest
  } finally {
    converting.value = false
  }
}
</script>

<template>
  <div>
    <p class="cxh-tab-intro">{{ t('authDialog.ssoIntro') }}</p>
    <el-alert type="info" show-icon :closable="false" :title="t('authDialog.ssoNotStored')" />
    <label class="cxh-sso-field">
      <span class="cxh-field-label">{{ t('authDialog.ssoLabel') }}</span>
      <el-input
        v-model="cookie"
        type="password"
        show-password
        autocomplete="off"
        class="cxh-mono"
        :placeholder="t('authDialog.ssoPlaceholder')"
        data-testid="sso-cookie"
      />
    </label>
    <div class="cxh-submit-row">
      <el-button type="primary" :loading="converting" :disabled="disabled || !cookie.trim()" data-testid="sso-convert" @click="handleConvert">
        {{ t('authDialog.ssoConvertBtn') }}
      </el-button>
    </div>
  </div>
</template>

<style scoped src="./auth-tab.css"></style>
<style scoped>
.cxh-sso-field { display: block; margin-top: 12px; }
</style>
