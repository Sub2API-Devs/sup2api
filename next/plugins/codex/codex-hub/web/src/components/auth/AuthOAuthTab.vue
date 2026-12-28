<script setup lang="ts">
import { computed, ref } from 'vue'
import { ElMessage } from 'element-plus'
import { CopyDocument, Link, TopRight } from '@element-plus/icons-vue'
import { exchangeCodexOAuth, startCodexOAuth } from '@/api/hub'
import type { AuthCommonFields, AuthCompleteResult } from '@/api/types'
import { usePreferences, type MessageKey } from '@/composables/usePreferences'
import { copyToClipboard, validateOAuthCallbackUrl, type CallbackValidation } from '@/utils/format'

const props = defineProps<{
  commonFields: AuthCommonFields
}>()

const emit = defineEmits<{
  (e: 'completed', res: AuthCompleteResult): void
}>()

const { t } = usePreferences()

const starting = ref(false)
const exchanging = ref(false)
const sessionId = ref('')
const authorizeUrl = ref('')
const callbackUrl = ref('')

const callbackState = computed(() => validateOAuthCallbackUrl(callbackUrl.value))

const CALLBACK_WARNING_KEYS: Partial<Record<CallbackValidation, MessageKey>> = {
  invalid: 'authDialog.oauthInvalidUrlWarn',
  denied: 'authDialog.oauthDeniedWarn',
  no_code: 'authDialog.oauthNoCodeWarn'
}

const callbackWarning = computed(() => {
  const key = CALLBACK_WARNING_KEYS[callbackState.value]
  return key ? t(key) : ''
})

async function handleGenerateLink() {
  starting.value = true
  try {
    const res = await startCodexOAuth(props.commonFields)
    sessionId.value = res.session_id
    authorizeUrl.value = res.authorize_url
    callbackUrl.value = ''
    ElMessage.success(t('authDialog.oauthGeneratedToast'))
  } catch {
    // Handled by apiRequest
  } finally {
    starting.value = false
  }
}

function openAuthWindow() {
  if (!authorizeUrl.value) return
  window.open(authorizeUrl.value, '_blank', 'noopener,noreferrer')
}

async function handleExchange() {
  if (!sessionId.value) {
    ElMessage.warning(t('authDialog.oauthGenerateFirstWarn'))
    return
  }
  if (callbackState.value !== 'ok') {
    ElMessage.warning(callbackWarning.value || t('authDialog.oauthPasteValidWarn'))
    return
  }
  exchanging.value = true
  try {
    const res = await exchangeCodexOAuth({
      ...props.commonFields,
      session_id: sessionId.value,
      callback_url: callbackUrl.value.trim()
    })
    ElMessage.success(t('authDialog.oauthSuccessToast'))
    emit('completed', res)
  } catch {
    // Handled by apiRequest
  } finally {
    exchanging.value = false
  }
}
</script>

<template>
  <div class="cxh-auth-tab">
    <div class="cxh-step-intro">
      {{ t('authDialog.oauthIntro') }}
    </div>

    <div class="cxh-action-bar">
      <el-button type="primary" :icon="Link" :loading="starting" @click="handleGenerateLink">
        {{ authorizeUrl ? t('authDialog.oauthRegenerateBtn') : t('authDialog.oauthGenerateBtn') }}
      </el-button>
    </div>

    <div v-if="authorizeUrl" class="cxh-oauth-flow-box">
      <div class="cxh-step-label">{{ t('authDialog.oauthStep1') }}</div>
      <div class="cxh-url-row">
        <el-input :model-value="authorizeUrl" readonly class="cxh-mono" />
        <el-button :icon="TopRight" type="primary" plain @click="openAuthWindow">{{ t('common.open') }}</el-button>
        <el-button :icon="CopyDocument" @click="copyToClipboard(authorizeUrl, t('authDialog.oauthLinkLabel'))">
          {{ t('common.copy') }}
        </el-button>
      </div>
      <div class="cxh-redirect-note">
        {{ t('authDialog.oauthRedirectNotePrefix') }}<code>http://127.0.0.1:1455/auth/callback?code=...</code>{{ t('authDialog.oauthRedirectNoteSuffix') }}
      </div>

      <div class="cxh-step-label cxh-mt-14">{{ t('authDialog.oauthStep2') }}</div>
      <el-input
        v-model="callbackUrl"
        type="textarea"
        :rows="2"
        placeholder="http://127.0.0.1:1455/auth/callback?code=...&state=..."
        class="cxh-mono"
      />
      <div v-if="callbackWarning" class="cxh-cb-warn">{{ callbackWarning }}</div>

      <div class="cxh-complete-bar">
        <el-button
          type="success"
          :loading="exchanging"
          :disabled="callbackState !== 'ok'"
          @click="handleExchange"
        >
          {{ t('authDialog.oauthCompleteBtn') }}
        </el-button>
      </div>
    </div>
  </div>
</template>

<style scoped>
.cxh-auth-tab { padding-top: 4px; }
.cxh-step-intro { font-size: 12.5px; color: var(--cxh-text-secondary); line-height: 1.55; margin-bottom: 12px; }
.cxh-action-bar { margin-bottom: 12px; }
.cxh-oauth-flow-box {
  padding: 14px;
  border-radius: 8px;
  background: var(--cxh-code-bg);
  border: 1px solid var(--cxh-code-border);
}
.cxh-step-label { font-size: 13px; font-weight: 600; color: var(--cxh-text); margin-bottom: 8px; }
.cxh-mt-14 { margin-top: 14px; }
.cxh-url-row { display: flex; gap: 8px; align-items: center; }
.cxh-redirect-note { margin-top: 8px; font-size: 12px; color: var(--cxh-muted); line-height: 1.5; }
.cxh-cb-warn { margin-top: 6px; font-size: 12px; color: var(--cxh-danger-text); }
.cxh-complete-bar { margin-top: 12px; display: flex; justify-content: flex-end; }
</style>
