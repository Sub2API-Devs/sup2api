<script setup lang="ts">
import { computed, ref } from 'vue'
import { ElMessage } from 'element-plus'
import { CopyDocument, Link } from '@element-plus/icons-vue'
import { ExternalLink } from '@subhub/web-kit'
import { exchangeGoogleOAuth, startGoogleOAuth } from '@/api/hub'
import type { AuthCommonFields, AuthCompleteResult, OAuthStartResponse } from '@/api/types'
import { copyToClipboard, t } from '@/kit'
import { callbackPayload, checkOAuthCallback } from '@/utils/callback'

const props = defineProps<{ commonFields: AuthCommonFields }>()
const emit = defineEmits<{ (e: 'completed', result: AuthCompleteResult): void }>()

const starting = ref(false)
const exchanging = ref(false)
const session = ref<OAuthStartResponse | null>(null)
const callback = ref('')

const callbackState = computed(() => checkOAuthCallback(callback.value))
const callbackWarning = computed(() => {
  if (callbackState.value === 'denied') return t('auth.oauthDenied')
  return callbackState.value === 'no_code' ? t('auth.oauthNoCode') : ''
})

async function handleStart() {
  starting.value = true
  try {
    const started = await startGoogleOAuth(props.commonFields)
    if (!started.session_id) {
      ElMessage.error(t('auth.oauthNoSession'))
      return
    }
    session.value = started
    callback.value = ''
  } catch {
    // Handled by apiRequest
  } finally {
    starting.value = false
  }
}

async function handleExchange() {
  if (!session.value || callbackState.value !== 'ok') return
  exchanging.value = true
  try {
    const result = await exchangeGoogleOAuth({
      ...props.commonFields,
      session_id: session.value.session_id,
      callback_url: callbackPayload(callback.value)
    })
    emit('completed', result)
  } catch {
    // Handled by apiRequest
  } finally {
    exchanging.value = false
  }
}
</script>

<template>
  <div class="agh-tab">
    <p class="agh-intro">{{ t('auth.oauthIntro') }}</p>
    <el-button type="primary" :icon="Link" :loading="starting" :disabled="exchanging" data-testid="btn-oauth-start" @click="handleStart">
      {{ session ? t('auth.oauthRestart') : t('auth.oauthStart') }}
    </el-button>

    <div v-if="session" class="agh-flow">
      <div class="agh-step">{{ t('auth.oauthStep1') }}</div>
      <div class="agh-url-row">
        <el-input :model-value="session.authorize_url" readonly class="cxh-mono" :aria-label="t('auth.oauthLink')" />
        <ExternalLink :url="session.authorize_url" :label="t('auth.oauthOpen')" size="default" />
        <el-button :icon="CopyDocument" data-testid="btn-oauth-copy" @click="copyToClipboard(session.authorize_url, t('auth.oauthLink'))">
          {{ t('common.copy') }}
        </el-button>
      </div>
      <p class="agh-hint">
        <template v-if="session.redirect_uri">{{ t('auth.oauthRedirect', { uri: session.redirect_uri }) }}</template>
        <template v-if="session.expires_in > 0">
          {{ t('auth.oauthExpires', { minutes: Math.ceil(session.expires_in / 60) }) }}
        </template>
      </p>

      <div class="agh-step">{{ t('auth.oauthStep2') }}</div>
      <el-input
        v-model="callback"
        type="textarea"
        :rows="3"
        class="cxh-mono"
        :placeholder="t('auth.oauthCallbackPlaceholder')"
        data-testid="input-callback"
      />
      <div v-if="callbackWarning" class="agh-warn" data-testid="callback-warning">{{ callbackWarning }}</div>
      <div class="agh-submit">
        <el-button
          type="primary"
          :loading="exchanging"
          :disabled="callbackState !== 'ok'"
          data-testid="btn-oauth-finish"
          @click="handleExchange"
        >
          {{ t('auth.oauthFinish') }}
        </el-button>
      </div>
    </div>
  </div>
</template>

<style scoped>
.agh-intro { margin: 0 0 12px; font-size: 12.5px; line-height: 1.55; color: var(--cxh-text-secondary); }
.agh-flow {
  margin-top: 12px;
  padding: 14px;
  border-radius: 8px;
  background: var(--cxh-code-bg);
  border: 1px solid var(--cxh-code-border);
}
.agh-step { margin-bottom: 8px; font-size: 13px; font-weight: 600; color: var(--cxh-text); }
.agh-url-row { display: flex; align-items: center; gap: 8px; }
.agh-url-row .el-button + .el-button { margin-left: 0; }
.agh-hint { margin: 8px 0 14px; font-size: 12px; line-height: 1.5; color: var(--cxh-muted); overflow-wrap: anywhere; }
.agh-warn { margin-top: 6px; font-size: 12px; color: var(--cxh-danger-text); }
.agh-submit { margin-top: 12px; display: flex; justify-content: flex-end; }
</style>
