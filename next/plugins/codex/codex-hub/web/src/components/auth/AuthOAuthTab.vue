<script setup lang="ts">
import { computed, ref } from 'vue'
import { ElMessage } from 'element-plus'
import { CopyDocument, Link, TopRight } from '@element-plus/icons-vue'
import { exchangeCodexOAuth, startCodexOAuth } from '@/api/hub'
import type { AuthCommonFields, AuthCompleteResult } from '@/api/types'
import { copyToClipboard, validateOAuthCallbackUrl } from '@/utils/format'

const props = defineProps<{
  commonFields: AuthCommonFields
}>()

const emit = defineEmits<{
  (e: 'completed', res: AuthCompleteResult): void
}>()

const starting = ref(false)
const exchanging = ref(false)
const sessionId = ref('')
const authorizeUrl = ref('')
const callbackUrl = ref('')

const callbackState = computed(() => validateOAuthCallbackUrl(callbackUrl.value))

const callbackWarning = computed(() => {
  if (callbackState.value === 'invalid') {
    return '回调地址格式不合法（包含非法转义或分号），请复制浏览器地址栏完整 URL'
  }
  if (callbackState.value === 'denied') {
    return '该回调地址包含 error 参数，授权被拒绝或失败，请重新生成授权链接'
  }
  if (callbackState.value === 'no_code') {
    return '回调地址中未检测到 code 参数，请确认粘贴的是同意授权后跳转的地址'
  }
  return ''
})

async function handleGenerateLink() {
  starting.value = true
  try {
    const res = await startCodexOAuth(props.commonFields)
    sessionId.value = res.session_id
    authorizeUrl.value = res.authorize_url
    callbackUrl.value = ''
    ElMessage.success('已生成 OAuth 授权链接')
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
    ElMessage.warning('请先生成 OAuth 授权链接')
    return
  }
  if (callbackState.value !== 'ok') {
    ElMessage.warning(callbackWarning.value || '请粘贴有效的回调 URL')
    return
  }
  exchanging.value = true
  try {
    const res = await exchangeCodexOAuth({
      ...props.commonFields,
      session_id: sessionId.value,
      callback_url: callbackUrl.value.trim()
    })
    ElMessage.success('OAuth 授权完成')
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
      与官方 Codex CLI 浏览器登录一致：经所配住宅代理发起 PKCE 授权，在浏览器登录 ChatGPT 同意授权后粘贴回调 URL 完成换票。
    </div>

    <div class="cxh-action-bar">
      <el-button type="primary" :icon="Link" :loading="starting" @click="handleGenerateLink">
        {{ authorizeUrl ? '重新生成 OAuth 授权链接' : '生成 OAuth 授权链接' }}
      </el-button>
    </div>

    <div v-if="authorizeUrl" class="cxh-oauth-flow-box">
      <div class="cxh-step-label">第一步：在浏览器打开以下授权链接并完成登录</div>
      <div class="cxh-url-row">
        <el-input :model-value="authorizeUrl" readonly class="cxh-mono" />
        <el-button :icon="TopRight" type="primary" plain @click="openAuthWindow">打开</el-button>
        <el-button :icon="CopyDocument" @click="copyToClipboard(authorizeUrl, 'OAuth 授权链接')">
          复制
        </el-button>
      </div>
      <div class="cxh-redirect-note">
        提示：同意授权后浏览器会跳转至 <code>http://127.0.0.1:1455/auth/callback?code=...</code>（页面打不开属正常现象），请复制地址栏中的完整网址粘贴到下方。
      </div>

      <div class="cxh-step-label cxh-mt-14">第二步：粘贴回调 URL 并完成授权</div>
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
          完成授权
        </el-button>
      </div>
    </div>
  </div>
</template>

<style scoped>
.cxh-auth-tab { padding-top: 4px; }
.cxh-step-intro { font-size: 12.5px; color: #475569; line-height: 1.55; margin-bottom: 12px; }
.cxh-action-bar { margin-bottom: 12px; }
.cxh-oauth-flow-box {
  padding: 14px;
  border-radius: 8px;
  background: #f8fafc;
  border: 1px solid #e2e8f0;
}
.cxh-step-label { font-size: 13px; font-weight: 600; color: #0f172a; margin-bottom: 8px; }
.cxh-mt-14 { margin-top: 14px; }
.cxh-url-row { display: flex; gap: 8px; align-items: center; }
.cxh-redirect-note { margin-top: 8px; font-size: 12px; color: #64748b; line-height: 1.5; }
.cxh-cb-warn { margin-top: 6px; font-size: 12px; color: #dc2626; }
.cxh-complete-bar { margin-top: 12px; display: flex; justify-content: flex-end; }
</style>
