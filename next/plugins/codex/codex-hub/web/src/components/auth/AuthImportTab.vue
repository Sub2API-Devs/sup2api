<script setup lang="ts">
import { reactive, ref } from 'vue'
import { ElMessage } from 'element-plus'
import { UploadFilled } from '@element-plus/icons-vue'
import { importAccountTokens } from '@/api/hub'
import type { AuthCommonFields, AuthCompleteResult } from '@/api/types'
import { usePreferences } from '@/composables/usePreferences'
import { parseAuthJsonInput } from '@/utils/format'

const props = defineProps<{
  commonFields: AuthCommonFields
}>()

const emit = defineEmits<{
  (e: 'completed', res: AuthCompleteResult): void
}>()

const { t } = usePreferences()

const rawJson = ref('')
const importing = ref(false)
const tokens = reactive({
  access_token: '',
  refresh_token: '',
  id_token: ''
})

function handleJsonPaste() {
  const parsed = parseAuthJsonInput(rawJson.value)
  if (parsed) {
    if (parsed.access_token) tokens.access_token = parsed.access_token
    if (parsed.refresh_token) tokens.refresh_token = parsed.refresh_token
    if (parsed.id_token) tokens.id_token = parsed.id_token
    ElMessage.success(t('authDialog.importExtractedToast'))
  }
}

async function handleImport() {
  if (rawJson.value.trim() && !tokens.access_token.trim()) {
    handleJsonPaste()
  }
  const at = tokens.access_token.trim()
  if (!at) {
    ElMessage.warning(t('authDialog.importRequiredWarn'))
    return
  }

  importing.value = true
  try {
    const res = await importAccountTokens({
      ...props.commonFields,
      access_token: at,
      refresh_token: tokens.refresh_token.trim() || undefined,
      id_token: tokens.id_token.trim() || undefined
    })
    ElMessage.success(t('authDialog.importSuccessToast'))
    emit('completed', res)
  } catch {
    // Handled by apiRequest
  } finally {
    importing.value = false
  }
}
</script>

<template>
  <div class="cxh-auth-tab">
    <div class="cxh-step-intro">
      {{ t('authDialog.importIntroPrefix') }}<code>~/.codex/auth.json</code>{{ t('authDialog.importIntroMid') }}<code>cxh_ak_...</code>{{ t('authDialog.importIntroSuffix') }}
    </div>

    <div class="cxh-json-box">
      <div class="cxh-field-lbl">{{ t('authDialog.importJsonBoxLabel') }}</div>
      <el-input
        v-model="rawJson"
        type="textarea"
        :rows="3"
        class="cxh-mono"
        :placeholder="t('authDialog.importJsonPlaceholder')"
        @input="handleJsonPaste"
      />
    </div>

    <div class="cxh-token-fields">
      <div>
        <div class="cxh-field-lbl">Access Token <span class="cxh-req">*</span></div>
        <el-input
          v-model="tokens.access_token"
          placeholder="eyJhbGciOiJSUzI1NiIs..."
          class="cxh-mono"
          clearable
        />
      </div>
      <div>
        <div class="cxh-field-lbl">{{ t('authDialog.importRefreshLabel') }}</div>
        <el-input
          v-model="tokens.refresh_token"
          placeholder="rt_..."
          class="cxh-mono"
          clearable
        />
      </div>
      <div>
        <div class="cxh-field-lbl">{{ t('authDialog.importIdTokenLabel') }}</div>
        <el-input
          v-model="tokens.id_token"
          placeholder="eyJhbGciOiJSUzI1NiIs..."
          class="cxh-mono"
          clearable
        />
      </div>
    </div>

    <div class="cxh-submit-bar">
      <el-button type="primary" :icon="UploadFilled" :loading="importing" @click="handleImport">
        {{ t('authDialog.importSubmitBtn') }}
      </el-button>
    </div>
  </div>
</template>

<style scoped>
.cxh-auth-tab { padding-top: 4px; }
.cxh-step-intro { font-size: 12.5px; color: var(--cxh-text-secondary); line-height: 1.55; margin-bottom: 12px; }
.cxh-json-box { margin-bottom: 12px; }
.cxh-field-lbl { font-size: 12px; font-weight: 600; color: var(--cxh-text-secondary); margin-bottom: 5px; }
.cxh-req { color: var(--cxh-danger-text); }
.cxh-token-fields { display: flex; flex-direction: column; gap: 10px; }
.cxh-submit-bar { margin-top: 14px; display: flex; justify-content: flex-end; }
</style>
