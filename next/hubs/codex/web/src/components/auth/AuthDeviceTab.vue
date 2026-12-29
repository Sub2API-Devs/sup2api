<script setup lang="ts">
import { ElMessage } from 'element-plus'
import { CopyDocument, Loading } from '@element-plus/icons-vue'
import { ExternalLink, formatSecondsClock, useDevicePolling } from '@subhub/web-kit'
import { copyToClipboard, t } from '@/kit'
import { pollDeviceOAuth, startDeviceOAuth } from '@/api/hub'
import type { AuthCommonFields, AuthCompleteResult } from '@/api/types'

const props = defineProps<{
  commonFields: AuthCommonFields
  /** The dialog is open; polling goes on while another tab is shown. */
  active: boolean
}>()

const emit = defineEmits<{
  (e: 'completed', res: AuthCompleteResult): void
}>()

const { starting, device, remainingSec, phase, failureText, restart } = useDevicePolling({
  active: () => props.active,
  start: () => startDeviceOAuth(props.commonFields),
  poll: (sessionId) => pollDeviceOAuth({ ...props.commonFields, session_id: sessionId }),
  onDone({ account = null, account_api_key = '' }) {
    ElMessage.success(t('authDialog.deviceSuccessToast'))
    emit('completed', { account, account_api_key })
  }
})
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
      <el-button type="primary" :loading="starting" @click="restart">
        {{ device ? t('authDialog.deviceRefetchBtn') : t('authDialog.deviceFetchBtn') }}
      </el-button>
    </div>

    <div v-if="device" class="cxh-device-box">
      <div class="cxh-device-row">
        <div>
          <div class="cxh-code-caption">{{ t('authDialog.deviceCodeCaption') }}</div>
          <div class="cxh-user-code cxh-mono">{{ device.user_code }}</div>
        </div>
        <div class="cxh-device-btns">
          <el-button :icon="CopyDocument" @click="copyToClipboard(device.user_code, t('authDialog.deviceCodeCopyLabel'))">
            {{ t('authDialog.deviceCopyCodeBtn') }}
          </el-button>
          <ExternalLink :url="device.verification_url" :label="t('authDialog.deviceOpenVerifyBtn')" size="default" />
        </div>
      </div>

      <div class="cxh-verify-url">
        {{ t('authDialog.deviceVerifyUrlPrefix') }}<code class="cxh-mono">{{ device.verification_url }}</code>
        <el-button
          size="small"
          link
          type="primary"
          @click="copyToClipboard(device.verification_url, t('authDialog.deviceVerifyUrlCopyLabel'))"
        >
          {{ t('authDialog.deviceCopyLinkBtn') }}
        </el-button>
      </div>

      <div v-if="phase === 'polling'" class="cxh-poll-status is-waiting">
        <el-icon class="is-loading"><Loading /></el-icon>
        <span>{{ t('authDialog.devicePollingText', { clock: formatSecondsClock(remainingSec) }) }}</span>
      </div>
      <div v-else-if="phase === 'expired'" class="cxh-poll-status is-err">
        {{ t('authDialog.deviceExpiredText') }}
      </div>
      <div v-else-if="phase === 'failed'" class="cxh-poll-status is-err">
        {{ failureText }}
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
