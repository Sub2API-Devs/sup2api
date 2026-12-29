<script setup lang="ts">
import { computed, ref } from 'vue'
import { ElMessage } from 'element-plus'
import { CopyDocument, Link, TopRight } from '@element-plus/icons-vue'
import { exchangeOAuth, startOAuth } from '@/api/hub'
import type { AuthCommonFields, AuthCompleteResult, OAuthStartResponse } from '@/api/types'
import { copyToClipboard, type MessageKey, t } from '@/kit'
import { validateCallbackUrl, type CallbackValidation } from '@/utils/credentials'
import { isHttpsUrl, openExternal } from '@/utils/format'

const props = defineProps<{
  commonFields: AuthCommonFields
  disabled?: boolean
}>()
const emit = defineEmits<{ (e: 'completed', res: AuthCompleteResult): void }>()

const team = ref(false)
const redirectUri = ref('')
const starting = ref(false)
const exchanging = ref(false)
const session = ref<OAuthStartResponse | null>(null)
const callbackUrl = ref('')

const callbackState = computed(() => validateCallbackUrl(callbackUrl.value))
const callbackExample = computed(() => `${session.value?.redirect_uri || 'http://127.0.0.1:<port>/callback'}?code=...&state=...`)

const CALLBACK_WARNINGS: Partial<Record<CallbackValidation, MessageKey>> = {
  invalid: 'authDialog.callbackInvalid',
  denied: 'authDialog.callbackDenied',
  no_code: 'authDialog.callbackNoCode'
}
const callbackWarning = computed(() => {
  const key = CALLBACK_WARNINGS[callbackState.value]
  return key ? t(key) : ''
})

async function handleStart() {
  starting.value = true
  try {
    session.value = await startOAuth({
      ...props.commonFields,
      team: team.value,
      redirect_uri: redirectUri.value.trim() || undefined
    })
    callbackUrl.value = ''
  } catch {
    // Shown by apiRequest
  } finally {
    starting.value = false
  }
}

async function handleExchange() {
  if (!session.value || callbackState.value !== 'ok') return
  exchanging.value = true
  try {
    const res = await exchangeOAuth({
      ...props.commonFields,
      session_id: session.value.session_id,
      callback_url: callbackUrl.value.trim()
    })
    ElMessage.success(t('authDialog.authorizedToast'))
    emit('completed', res)
  } catch {
    // Shown by apiRequest
  } finally {
    exchanging.value = false
  }
}
</script>

<template>
  <div>
    <p class="cxh-tab-intro">{{ t('authDialog.oauthIntro') }}</p>
    <div class="cxh-tab-options">
      <el-checkbox v-model="team" data-testid="oauth-team">{{ t('authDialog.teamLabel') }}</el-checkbox>
      <el-input
        v-model="redirectUri"
        class="cxh-redirect-input"
        size="small"
        :placeholder="t('authDialog.redirectPlaceholder')"
        :aria-label="t('authDialog.redirectLabel')"
        data-testid="oauth-redirect"
        clearable
      />
    </div>
    <el-button type="primary" :icon="Link" :loading="starting" :disabled="disabled" data-testid="oauth-start" @click="handleStart">
      {{ session ? t('authDialog.oauthRestartBtn') : t('authDialog.oauthStartBtn') }}
    </el-button>

    <div v-if="session" class="cxh-flow-box">
      <div class="cxh-step">{{ t('authDialog.oauthStep1') }}</div>
      <div class="cxh-url-row">
        <el-input :model-value="session.authorize_url" readonly class="cxh-mono" data-testid="oauth-url" />
        <el-button type="primary" plain :icon="TopRight" :disabled="!isHttpsUrl(session.authorize_url)" data-testid="oauth-open" @click="openExternal(session.authorize_url)">{{ t('common.open') }}</el-button>
        <el-button :icon="CopyDocument" @click="copyToClipboard(session.authorize_url, t('authDialog.oauthLinkLabel'))">
          {{ t('common.copy') }}
        </el-button>
      </div>
      <div class="cxh-step cxh-step-next">{{ t('authDialog.oauthStep2') }}</div>
      <el-input v-model="callbackUrl" type="textarea" :rows="2" class="cxh-mono" :placeholder="callbackExample" data-testid="oauth-callback" />
      <div v-if="callbackWarning" class="cxh-warning">{{ callbackWarning }}</div>
      <div class="cxh-hint">{{ t('authDialog.oauthNote') }}</div>
      <div class="cxh-submit-row">
        <el-button
          type="success"
          :loading="exchanging"
          :disabled="disabled || callbackState !== 'ok'"
          data-testid="oauth-exchange"
          @click="handleExchange"
        >
          {{ t('authDialog.oauthFinishBtn') }}
        </el-button>
      </div>
    </div>
  </div>
</template>

<style scoped src="./auth-tab.css"></style>
<style scoped>
.cxh-redirect-input { flex: 1; min-width: 260px; }
.cxh-url-row { display: flex; align-items: center; gap: 8px; }
.cxh-url-row .el-button { margin-left: 0; }
</style>
