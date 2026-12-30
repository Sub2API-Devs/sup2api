<script setup lang="ts">
import { ref } from 'vue'
import { ElMessage } from 'element-plus'
import { CopyDocument, Loading } from '@element-plus/icons-vue'
import { ExternalLink, formatSecondsClock, useDevicePolling } from '@subhub/web-kit'
import { pollDeviceOAuth, startDeviceOAuth } from '@/api/hub'
import type { AuthCommonFields, AuthCompleteResult } from '@/api/types'
import { copyToClipboard, t } from '@/kit'

const props = defineProps<{
  commonFields: AuthCommonFields
  /** The dialog is open; polling goes on while another tab is shown. */
  active: boolean
  disabled?: boolean
}>()
const emit = defineEmits<{ (e: 'completed', res: AuthCompleteResult): void }>()

const team = ref(false)

const { starting, device, remainingSec, phase, failureText, restart } = useDevicePolling({
  active: () => props.active,
  start: () => startDeviceOAuth({ ...props.commonFields, team: team.value }),
  poll: (sessionId) => pollDeviceOAuth({ ...props.commonFields, session_id: sessionId }),
  onDone({ account, account_api_key }) {
    ElMessage.success(t('authDialog.authorizedToast'))
    emit('completed', { account, account_api_key })
  }
})
</script>

<template>
  <div>
    <p class="cxh-tab-intro">{{ t('authDialog.deviceIntro') }}</p>
    <div class="cxh-tab-options">
      <el-checkbox v-model="team" data-testid="device-team">{{ t('authDialog.teamLabel') }}</el-checkbox>
    </div>
    <el-button type="primary" :loading="starting" :disabled="disabled" data-testid="device-start" @click="restart">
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
          <ExternalLink :url="device.verification_url" :label="t('authDialog.deviceOpenBtn')" size="default" data-testid="device-open" />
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
