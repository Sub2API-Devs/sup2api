<script setup lang="ts">
import { onBeforeUnmount, ref, watch } from 'vue'
import { ElMessage } from 'element-plus'
import { CopyDocument, Loading, TopRight } from '@element-plus/icons-vue'
import { pollDeviceOAuth, startDeviceOAuth } from '@/api/hub'
import type { AuthCommonFields, AuthCompleteResult } from '@/api/types'
import { copyToClipboard, formatSecondsClock } from '@/utils/format'

const props = defineProps<{
  commonFields: AuthCommonFields
  active: boolean
}>()

const emit = defineEmits<{
  (e: 'completed', res: AuthCompleteResult): void
}>()

const starting = ref(false)
const sessionId = ref('')
const verificationUrl = ref('')
const userCode = ref('')
const remainingSec = ref(0)
const pollStatus = ref<'idle' | 'polling' | 'expired' | 'error'>('idle')
const errorText = ref('')

let pollGen = 0
let unmounted = false
let pollTimeout: ReturnType<typeof setTimeout> | null = null
let countdownTimer: ReturnType<typeof setInterval> | null = null
let consecutiveFailures = 0

function clearTimers() {
  pollGen += 1
  if (pollTimeout !== null) {
    clearTimeout(pollTimeout)
    pollTimeout = null
  }
  if (countdownTimer !== null) {
    clearInterval(countdownTimer)
    countdownTimer = null
  }
}

watch(
  () => props.active,
  (isActive) => {
    if (!isActive) {
      clearTimers()
      starting.value = false
      if (pollStatus.value === 'polling') {
        pollStatus.value = 'idle'
      }
    }
  }
)

onBeforeUnmount(() => {
  unmounted = true
  clearTimers()
})

function scheduleNextPoll(intervalSec: number, gen = pollGen) {
  if (gen !== pollGen || pollStatus.value !== 'polling' || !props.active || unmounted) return
  if (pollTimeout !== null) {
    clearTimeout(pollTimeout)
    pollTimeout = null
  }
  const delayMs = Math.max(2, intervalSec || 5) * 1000
  pollTimeout = setTimeout(() => {
    pollTimeout = null
    void executePoll(intervalSec, gen)
  }, delayMs)
}

async function executePoll(currentIntervalSec: number, gen: number) {
  if (gen !== pollGen || pollStatus.value !== 'polling' || !sessionId.value || !props.active || unmounted) return
  try {
    const res = await pollDeviceOAuth({
      ...props.commonFields,
      session_id: sessionId.value
    })
    if (gen !== pollGen || !props.active || unmounted) return
    consecutiveFailures = 0
    if (res.status === 'done') {
      clearTimers()
      pollStatus.value = 'idle'
      ElMessage.success('设备码授权成功')
      emit('completed', {
        account: res.account ?? null,
        account_api_key: res.account_api_key ?? ''
      })
      return
    }
    if (res.status === 'expired') {
      clearTimers()
      pollStatus.value = 'expired'
      return
    }
    if (res.status === 'error') {
      clearTimers()
      pollStatus.value = 'error'
      errorText.value = res.message || '设备码授权失败'
      return
    }
    scheduleNextPoll(res.interval ?? currentIntervalSec, gen)
  } catch (err) {
    if (gen !== pollGen || !props.active || unmounted) return
    consecutiveFailures += 1
    if (consecutiveFailures >= 4) {
      clearTimers()
      pollStatus.value = 'error'
      errorText.value = err instanceof Error ? err.message : '轮询设备码状态连续失败'
      return
    }
    scheduleNextPoll(currentIntervalSec, gen)
  }
}

async function handleStartDevice() {
  if (!props.active || unmounted) return
  clearTimers()
  const gen = pollGen
  starting.value = true
  errorText.value = ''
  consecutiveFailures = 0
  try {
    const res = await startDeviceOAuth(props.commonFields)
    if (gen !== pollGen || !props.active || unmounted) return
    sessionId.value = res.session_id
    verificationUrl.value = res.verification_url
    userCode.value = res.user_code
    remainingSec.value = res.expires_in > 0 ? res.expires_in : 900
    pollStatus.value = 'polling'

    countdownTimer = setInterval(() => {
      if (gen !== pollGen || !props.active || unmounted) {
        clearTimers()
        return
      }
      if (remainingSec.value <= 1) {
        remainingSec.value = 0
        clearTimers()
        pollStatus.value = 'expired'
      } else {
        remainingSec.value -= 1
      }
    }, 1000)

    scheduleNextPoll(res.interval > 0 ? res.interval : 5, gen)
  } catch {
    // Handled by apiRequest
  } finally {
    if (gen === pollGen) {
      starting.value = false
    }
  }
}

function openVerifyUrl() {
  if (!verificationUrl.value) return
  window.open(verificationUrl.value, '_blank', 'noopener,noreferrer')
}
</script>

<template>
  <div class="cxh-auth-tab">
    <div class="cxh-step-intro">
      先在 ChatGPT
      <a href="https://chatgpt.com/settings/security" target="_blank" rel="noopener noreferrer">
        账户安全设置
      </a>
      开启「为 Codex 启用设备代码登录」，获取设备码后在浏览器输入验证码，本窗口将自动轮询完成入库。
    </div>

    <div class="cxh-action-bar">
      <el-button type="primary" :loading="starting" @click="handleStartDevice">
        {{ userCode ? '重新获取设备码' : '获取设备码' }}
      </el-button>
    </div>

    <div v-if="userCode" class="cxh-device-box">
      <div class="cxh-device-row">
        <div>
          <div class="cxh-code-caption">一次性设备验证码</div>
          <div class="cxh-user-code cxh-mono">{{ userCode }}</div>
        </div>
        <div class="cxh-device-btns">
          <el-button :icon="CopyDocument" @click="copyToClipboard(userCode, '设备验证码')">
            复制验证码
          </el-button>
          <el-button type="primary" :icon="TopRight" @click="openVerifyUrl">
            打开验证页
          </el-button>
        </div>
      </div>

      <div class="cxh-verify-url">
        验证地址：<code class="cxh-mono">{{ verificationUrl }}</code>
        <el-button
          size="small"
          link
          type="primary"
          @click="copyToClipboard(verificationUrl, '验证地址')"
        >
          复制链接
        </el-button>
      </div>

      <div v-if="pollStatus === 'polling'" class="cxh-poll-status is-waiting">
        <el-icon class="is-loading"><Loading /></el-icon>
        <span>正在自动轮询等待浏览器确认授权…（剩余有效期 {{ formatSecondsClock(remainingSec) }}）</span>
      </div>
      <div v-else-if="pollStatus === 'expired'" class="cxh-poll-status is-err">
        验证码已过期，请点击上方「重新获取设备码」。
      </div>
      <div v-else-if="pollStatus === 'error'" class="cxh-poll-status is-err">
        {{ errorText }}
      </div>
    </div>
  </div>
</template>

<style scoped>
.cxh-auth-tab { padding-top: 4px; }
.cxh-step-intro { font-size: 12.5px; color: #475569; line-height: 1.55; margin-bottom: 12px; }
.cxh-step-intro a { color: #2563eb; text-decoration: none; font-weight: 500; }
.cxh-action-bar { margin-bottom: 12px; }
.cxh-device-box {
  padding: 16px;
  border-radius: 8px;
  background: #f8fafc;
  border: 1px solid #e2e8f0;
}
.cxh-device-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  flex-wrap: wrap;
}
.cxh-code-caption { font-size: 12px; color: #64748b; }
.cxh-user-code {
  margin-top: 4px;
  font-size: 24px;
  font-weight: 700;
  letter-spacing: 2px;
  color: #0f172a;
}
.cxh-device-btns { display: flex; gap: 8px; }
.cxh-verify-url { margin-top: 12px; font-size: 12px; color: #475569; }
.cxh-poll-status {
  margin-top: 12px;
  padding: 8px 12px;
  border-radius: 6px;
  font-size: 12.5px;
  display: flex;
  align-items: center;
  gap: 8px;
}
.cxh-poll-status.is-waiting { background: #eff6ff; color: #1d4ed8; }
.cxh-poll-status.is-err { background: #fef2f2; color: #dc2626; }
</style>
