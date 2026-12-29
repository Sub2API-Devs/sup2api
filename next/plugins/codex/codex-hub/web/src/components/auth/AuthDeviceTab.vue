<script setup lang="ts">
import { computed, onBeforeUnmount, ref, shallowRef, watch } from 'vue'
import { ElMessage } from 'element-plus'
import { CopyDocument, Loading, TopRight } from '@element-plus/icons-vue'
import { describeError } from '@/api/client'
import { pollDeviceOAuth, startDeviceOAuth } from '@/api/hub'
import type { AuthCommonFields, AuthCompleteResult } from '@/api/types'
import { localizeBilingualMessage, usePreferences } from '@/composables/usePreferences'
import { copyToClipboard, formatSecondsClock } from '@/utils/format'

const props = defineProps<{
  commonFields: AuthCommonFields
  active: boolean
}>()

const emit = defineEmits<{
  (e: 'completed', res: AuthCompleteResult): void
}>()

const { t } = usePreferences()

const starting = ref(false)
const sessionId = ref('')
const verificationUrl = ref('')
const userCode = ref('')
const remainingSec = ref(0)
const pollStatus = ref<'idle' | 'polling' | 'expired' | 'error'>('idle')
// Kept unlocalized so the message follows a language switch while it stays on screen.
const pollFailure = shallowRef<{ message: string } | { error: unknown } | null>(null)
const errorText = computed(() => {
  const failure = pollFailure.value
  if (!failure) return ''
  if ('error' in failure) return describeError(failure.error, 'authDialog.devicePollFailedFallback')
  return localizeBilingualMessage(failure.message) || t('authDialog.deviceFailedFallback')
})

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
      ElMessage.success(t('authDialog.deviceSuccessToast'))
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
      pollFailure.value = { message: res.message ?? '' }
      return
    }
    scheduleNextPoll(res.interval ?? currentIntervalSec, gen)
  } catch (err) {
    if (gen !== pollGen || !props.active || unmounted) return
    consecutiveFailures += 1
    if (consecutiveFailures >= 4) {
      clearTimers()
      pollStatus.value = 'error'
      pollFailure.value = { error: err }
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
  pollFailure.value = null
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
      {{ t('authDialog.deviceIntroPrefix')
      }}<a href="https://chatgpt.com/settings/security" target="_blank" rel="noopener noreferrer">{{
        t('authDialog.deviceSecurityLink')
      }}</a>{{ t('authDialog.deviceIntroSuffix') }}
    </div>

    <div class="cxh-action-bar">
      <el-button type="primary" :loading="starting" @click="handleStartDevice">
        {{ userCode ? t('authDialog.deviceRefetchBtn') : t('authDialog.deviceFetchBtn') }}
      </el-button>
    </div>

    <div v-if="userCode" class="cxh-device-box">
      <div class="cxh-device-row">
        <div>
          <div class="cxh-code-caption">{{ t('authDialog.deviceCodeCaption') }}</div>
          <div class="cxh-user-code cxh-mono">{{ userCode }}</div>
        </div>
        <div class="cxh-device-btns">
          <el-button :icon="CopyDocument" @click="copyToClipboard(userCode, t('authDialog.deviceCodeCopyLabel'))">
            {{ t('authDialog.deviceCopyCodeBtn') }}
          </el-button>
          <el-button type="primary" :icon="TopRight" @click="openVerifyUrl">
            {{ t('authDialog.deviceOpenVerifyBtn') }}
          </el-button>
        </div>
      </div>

      <div class="cxh-verify-url">
        {{ t('authDialog.deviceVerifyUrlPrefix') }}<code class="cxh-mono">{{ verificationUrl }}</code>
        <el-button
          size="small"
          link
          type="primary"
          @click="copyToClipboard(verificationUrl, t('authDialog.deviceVerifyUrlCopyLabel'))"
        >
          {{ t('authDialog.deviceCopyLinkBtn') }}
        </el-button>
      </div>

      <div v-if="pollStatus === 'polling'" class="cxh-poll-status is-waiting">
        <el-icon class="is-loading"><Loading /></el-icon>
        <span>{{ t('authDialog.devicePollingText', { clock: formatSecondsClock(remainingSec) }) }}</span>
      </div>
      <div v-else-if="pollStatus === 'expired'" class="cxh-poll-status is-err">
        {{ t('authDialog.deviceExpiredText') }}
      </div>
      <div v-else-if="pollStatus === 'error'" class="cxh-poll-status is-err">
        {{ errorText }}
      </div>
    </div>
  </div>
</template>

<style scoped>
.cxh-auth-tab { padding-top: 4px; }
.cxh-step-intro { font-size: 12.5px; color: var(--cxh-text-secondary); line-height: 1.55; margin-bottom: 12px; }
.cxh-step-intro a { color: var(--cxh-accent-text); text-decoration: none; font-weight: 500; }
.cxh-action-bar { margin-bottom: 12px; }
.cxh-device-box {
  padding: 16px;
  border-radius: 8px;
  background: var(--cxh-code-bg);
  border: 1px solid var(--cxh-code-border);
}
.cxh-device-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  flex-wrap: wrap;
}
.cxh-code-caption { font-size: 12px; color: var(--cxh-muted); }
.cxh-user-code {
  margin-top: 4px;
  font-size: 24px;
  font-weight: 700;
  letter-spacing: 2px;
  color: var(--cxh-text);
}
.cxh-device-btns { display: flex; gap: 8px; }
.cxh-verify-url { margin-top: 12px; font-size: 12px; color: var(--cxh-text-secondary); }
.cxh-poll-status {
  margin-top: 12px;
  padding: 8px 12px;
  border-radius: 6px;
  font-size: 12.5px;
  display: flex;
  align-items: center;
  gap: 8px;
}
.cxh-poll-status.is-waiting { background: var(--cxh-info-bg); color: var(--cxh-info-text); }
.cxh-poll-status.is-err { background: var(--cxh-danger-bg); color: var(--cxh-danger-text); }
</style>
