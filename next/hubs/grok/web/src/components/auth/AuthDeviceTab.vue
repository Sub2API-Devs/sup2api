<script setup lang="ts">
import { computed, onBeforeUnmount, ref, shallowRef, watch } from 'vue'
import { ElMessage } from 'element-plus'
import { CopyDocument, Loading, TopRight } from '@element-plus/icons-vue'
import { HubApiError } from '@subhub/web-kit'
import { pollDeviceOAuth, startDeviceOAuth } from '@/api/hub'
import type { AuthCommonFields, AuthCompleteResult, DeviceStartResponse } from '@/api/types'
import { copyToClipboard, describeError, localizeBilingualMessage, t } from '@/kit'
import { formatSecondsClock, isHttpsUrl, openExternal } from '@/utils/format'

const MAX_FAILURES = 4
const MIN_INTERVAL_SEC = 2
const DEFAULT_INTERVAL_SEC = 5
const DEFAULT_LIFETIME_SEC = 900
const EXPIRED_CODES = new Set(['session_expired', 'expired_token'])

const props = defineProps<{
  commonFields: AuthCommonFields
  /** The dialog is open; polling goes on while another tab is shown. */
  active: boolean
  disabled?: boolean
}>()
const emit = defineEmits<{ (e: 'completed', res: AuthCompleteResult): void }>()

type Phase = 'idle' | 'polling' | 'expired' | 'failed'

const team = ref(false)
const starting = ref(false)
const device = ref<DeviceStartResponse | null>(null)
const remainingSec = ref(0)
const phase = ref<Phase>('idle')
// Kept unlocalized so the message follows a language switch while it stays on screen.
const failure = shallowRef<{ message: string } | { error: unknown }>({ message: '' })
const failureText = computed(() =>
  'error' in failure.value
    ? describeError(failure.value.error, 'authDialog.deviceFailed')
    : localizeBilingualMessage(failure.value.message) || t('authDialog.deviceFailed')
)

/** Counts the started flows: an answer belonging to an earlier one is dropped. */
let flow = 0
let failures = 0
let pollTimer: ReturnType<typeof setTimeout> | undefined
let countdownTimer: ReturnType<typeof setInterval> | undefined

function endFlow(next: Phase) {
  flow += 1
  clearTimeout(pollTimer)
  clearInterval(countdownTimer)
  starting.value = false
  phase.value = next
}

function fail(reason: { message: string } | { error: unknown }) {
  endFlow('failed')
  failure.value = reason
}

watch(
  () => props.active,
  (active) => {
    if (active) return
    endFlow('idle')
    device.value = null
  }
)
onBeforeUnmount(() => endFlow('idle'))

function schedulePoll(sessionId: string, intervalSec: number) {
  const delay = Math.max(MIN_INTERVAL_SEC, intervalSec || DEFAULT_INTERVAL_SEC)
  pollTimer = setTimeout(() => void poll(sessionId, delay), delay * 1000)
}

/** A refused request stays refused; a network or upstream failure may pass. */
const isFinal = (err: unknown): boolean =>
  err instanceof HubApiError && err.status >= 400 && err.status < 500 && err.status !== 408 && err.status !== 429

async function poll(sessionId: string, intervalSec: number) {
  const current = flow
  try {
    const res = await pollDeviceOAuth({ ...props.commonFields, session_id: sessionId })
    if (current !== flow) return
    failures = 0
    if (res.status === 'pending') {
      schedulePoll(sessionId, res.interval ?? intervalSec)
    } else if (res.status === 'expired') {
      endFlow('expired')
    } else if (res.status === 'error') {
      fail({ message: res.message })
    } else {
      endFlow('idle')
      ElMessage.success(t('authDialog.authorizedToast'))
      emit('completed', { account: res.account, account_api_key: res.account_api_key })
    }
  } catch (err) {
    if (current !== flow) return
    failures += 1
    if (err instanceof HubApiError && EXPIRED_CODES.has(err.code)) endFlow('expired')
    else if (isFinal(err) || failures >= MAX_FAILURES) fail({ error: err })
    else schedulePoll(sessionId, intervalSec)
  }
}

function tickCountdown() {
  remainingSec.value -= 1
  if (remainingSec.value <= 0) endFlow('expired')
}

async function handleStart() {
  endFlow('idle')
  const current = flow
  starting.value = true
  device.value = null
  failures = 0
  try {
    const res = await startDeviceOAuth({ ...props.commonFields, team: team.value })
    if (current !== flow) return
    device.value = res
    remainingSec.value = res.expires_in > 0 ? res.expires_in : DEFAULT_LIFETIME_SEC
    phase.value = 'polling'
    countdownTimer = setInterval(tickCountdown, 1000)
    schedulePoll(res.session_id, res.interval)
  } catch {
    // Shown by apiRequest
  } finally {
    if (current === flow) starting.value = false
  }
}
</script>

<template>
  <div>
    <p class="cxh-tab-intro">{{ t('authDialog.deviceIntro') }}</p>
    <div class="cxh-tab-options">
      <el-checkbox v-model="team" data-testid="device-team">{{ t('authDialog.teamLabel') }}</el-checkbox>
    </div>
    <el-button type="primary" :loading="starting" :disabled="disabled" data-testid="device-start" @click="handleStart">
      {{ device ? t('authDialog.deviceRestartBtn') : t('authDialog.deviceStartBtn') }}
    </el-button>

    <div v-if="device" class="cxh-flow-box">
      <div class="cxh-device-row">
        <div>
          <div class="cxh-hint">{{ t('authDialog.deviceCodeLabel') }}</div>
          <div class="cxh-user-code cxh-mono" data-testid="device-code">{{ device.user_code }}</div>
        </div>
        <div class="cxh-device-btns">
          <el-button :icon="CopyDocument" @click="copyToClipboard(device.user_code, t('authDialog.deviceCodeLabel'))">
            {{ t('authDialog.deviceCopyBtn') }}
          </el-button>
          <el-button
            type="primary"
            :icon="TopRight"
            :disabled="!isHttpsUrl(device.verification_url)"
            data-testid="device-open"
            @click="openExternal(device.verification_url)"
          >
            {{ t('authDialog.deviceOpenBtn') }}
          </el-button>
        </div>
      </div>

      <div class="cxh-hint">
        {{ t('authDialog.deviceUrlLabel') }}
        <code class="cxh-mono cxh-verify-url" data-testid="device-url">{{ device.verification_url }}</code>
        <el-button size="small" link type="primary" @click="copyToClipboard(device.verification_url, t('authDialog.deviceUrlLabel'))">
          {{ t('common.copy') }}
        </el-button>
      </div>

      <div v-if="phase === 'polling'" class="cxh-poll-state" data-testid="device-waiting">
        <el-icon class="is-loading"><Loading /></el-icon>
        {{ t('authDialog.deviceWaiting', { clock: formatSecondsClock(remainingSec) }) }}
      </div>
      <div v-else-if="phase === 'expired'" class="cxh-poll-state is-error">{{ t('authDialog.deviceExpired') }}</div>
      <div v-else-if="phase === 'failed'" class="cxh-poll-state is-error">{{ failureText }}</div>
    </div>
  </div>
</template>

<style scoped src="./auth-tab.css"></style>
<style scoped>
.cxh-device-row { display: flex; align-items: center; justify-content: space-between; gap: 12px; flex-wrap: wrap; }
.cxh-device-btns { display: flex; gap: 8px; }
.cxh-device-btns .el-button { margin-left: 0; }
.cxh-user-code { margin-top: 2px; font-size: 24px; font-weight: 700; letter-spacing: 2px; color: var(--cxh-text); }
.cxh-verify-url { word-break: break-all; color: var(--cxh-text-secondary); }
.cxh-poll-state {
  margin-top: 12px;
  padding: 8px 12px;
  border-radius: 6px;
  font-size: 12.5px;
  display: flex;
  align-items: center;
  gap: 8px;
  background: var(--cxh-info-bg);
  color: var(--cxh-info-text);
}
.cxh-poll-state.is-error { background: var(--cxh-danger-bg); color: var(--cxh-danger-text); }
</style>
