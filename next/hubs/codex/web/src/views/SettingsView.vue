<script setup lang="ts">
import { computed } from 'vue'
import { ElMessage } from 'element-plus'
import { Check, RefreshLeft } from '@element-plus/icons-vue'
import { useHubSettings } from '@subhub/web-kit'
import { DEFAULT_HUB_SETTINGS, fetchHubSettings, saveHubSettings } from '@/api/hub'
import { t } from '@/kit'
import { CODEX_OFFICIAL_VERSION } from '@/utils/presets'
import ClientIdentityFields from '@/components/ClientIdentityFields.vue'
import TimezoneSelect from '@/components/TimezoneSelect.vue'

const { loading, loadFailed, saving, form, locked, reload, submit } = useHubSettings({
  load: fetchHubSettings,
  save: saveHubSettings
})

const autoResetRuleSummary = computed(() => {
  if (!form.value) return ''
  const { auto_reset_threshold_dir: dir, auto_reset_days: days } = form.value
  return t(dir === 'lte' ? 'settings.rulePreviewLte' : 'settings.rulePreviewGte', { days })
})

function handleRestoreDefaults() {
  form.value = { ...form.value, ...DEFAULT_HUB_SETTINGS }
  ElMessage.info(t('settings.restoredToast'))
}

async function handleSave() {
  if (form.value && !form.value.user_agent.trim()) {
    ElMessage.warning(t('identity.userAgentRequired'))
    return
  }
  if (await submit()) ElMessage.success(t('settings.savedToast'))
}
</script>

<template>
  <div v-loading="loading" class="cxh-settings-page">
    <div class="cxh-page-header">
      <div>
        <h2 class="cxh-page-title">{{ t('settings.title') }}</h2>
        <p class="cxh-page-subtitle">
          {{ t('settings.subtitle') }}
        </p>
      </div>
      <div class="cxh-header-btns">
        <el-button :icon="RefreshLeft" :disabled="locked" @click="handleRestoreDefaults">{{ t('settings.restoreDefaultsBtn') }}</el-button>
        <el-button type="primary" :icon="Check" :loading="saving" :disabled="locked" @click="handleSave">
          {{ t('settings.saveBtn') }}
        </el-button>
      </div>
    </div>

    <el-alert v-if="loadFailed" type="error" show-icon :closable="false" :title="t('settings.loadFailed')">
      <el-button size="small" data-testid="btn-reload-settings" @click="reload">
        {{ t('settings.retryBtn') }}
      </el-button>
    </el-alert>

    <el-form v-if="form" :disabled="locked" class="cxh-settings-stack">
      <el-card shadow="never" class="cxh-card">
        <template #header>
          <div class="cxh-sec-title">{{ t('settings.sec1Title', { version: CODEX_OFFICIAL_VERSION }) }}</div>
        </template>
        <div class="cxh-sec-desc">
          {{ t('settings.sec1Desc') }}
        </div>
        <ClientIdentityFields
          v-model:originator="form.originator"
          v-model:user-agent="form.user_agent"
          required
        />
        <div class="cxh-timezone-row">
          <div class="cxh-switch-title">{{ t('timezone.label') }}</div>
          <div class="cxh-switch-desc">{{ t('settings.timezoneDesc') }}</div>
          <TimezoneSelect v-model="form.timezone">
            <el-option :label="t('settings.timezoneServer', { zone: form.server_timezone ?? '' })" value="server" />
          </TimezoneSelect>
        </div>
      </el-card>

      <el-card shadow="never" class="cxh-card">
        <template #header>
          <div class="cxh-sec-title">{{ t('settings.sec2Title') }}</div>
        </template>

        <div class="cxh-switch-list">
          <div class="cxh-switch-item">
            <div class="cxh-switch-meta">
              <div class="cxh-switch-title">{{ t('settings.sessionKeepaliveTitle') }}</div>
              <div class="cxh-switch-desc">
                {{ t('settings.sessionKeepaliveDesc') }}
              </div>
            </div>
            <el-switch v-model="form.telemetry_enabled" :aria-label="t('settings.sessionKeepaliveTitle')" />
          </div>

          <div class="cxh-switch-item">
            <div class="cxh-switch-meta">
              <div class="cxh-switch-title">{{ t('settings.nativeWsTitle') }}</div>
              <div class="cxh-switch-desc">
                {{ t('settings.nativeWsDesc') }}
              </div>
            </div>
            <el-switch v-model="form.native_websocket_enabled" :aria-label="t('settings.nativeWsTitle')" />
          </div>

          <div v-if="form.native_websocket_enabled" class="cxh-sub-field">
            <span class="cxh-sub-label">{{ t('settings.wsMaxConnsLabel') }}</span>
            <el-input-number v-model="form.ws_max_connections" :min="1" :max="1024" :step="1" value-on-clear="min" />
          </div>

          <div class="cxh-switch-item">
            <div class="cxh-switch-meta">
              <div class="cxh-switch-title">{{ t('settings.rectifyTitle') }}</div>
              <div class="cxh-switch-desc">
                {{ t('settings.rectifyDesc') }}
              </div>
            </div>
            <el-switch v-model="form.encrypted_rectify_enabled" :aria-label="t('settings.rectifyTitle')" />
          </div>

          <div class="cxh-switch-item">
            <div class="cxh-switch-meta">
              <div class="cxh-switch-title">{{ t('settings.requireProxyTitle') }}</div>
              <div class="cxh-switch-desc">
                {{ t('settings.requireProxyDesc') }}
              </div>
            </div>
            <el-switch v-model="form.require_proxy" :aria-label="t('settings.requireProxyTitle')" />
          </div>
        </div>
      </el-card>

      <el-card shadow="never" class="cxh-card">
        <template #header>
          <div class="cxh-sec-title">{{ t('settings.sec3Title') }}</div>
        </template>

        <div class="cxh-switch-list">
          <div class="cxh-switch-item">
            <div class="cxh-switch-meta">
              <div class="cxh-switch-title">{{ t('settings.autoResetTitle') }}</div>
              <div class="cxh-switch-desc">
                {{ t('settings.autoResetDesc') }}
              </div>
            </div>
            <el-switch v-model="form.auto_reset_enabled" :aria-label="t('settings.autoResetTitle')" />
          </div>

          <div class="cxh-threshold-box">
            <div class="cxh-threshold-controls">
              <span class="cxh-sub-label">{{ t('settings.thresholdLabel') }}</span>
              <el-select v-model="form.auto_reset_threshold_dir" style="width: 160px">
                <el-option :label="t('settings.dirGteOption')" value="gte" />
                <el-option :label="t('settings.dirLteOption')" value="lte" />
              </el-select>
              <el-input-number
                v-model="form.auto_reset_days"
                :min="0"
                :max="7"
                value-on-clear="min"
                :step="0.5"
                :precision="1"
              />
              <span class="cxh-muted-text">{{ t('settings.daysRangeHint') }}</span>
            </div>
            <div class="cxh-rule-preview">{{ autoResetRuleSummary }}</div>
          </div>

          <div class="cxh-switch-item">
            <div class="cxh-switch-meta">
              <div class="cxh-switch-title">{{ t('settings.autoCreditsTitle') }}</div>
              <div class="cxh-switch-desc">
                {{ t('settings.autoCreditsDesc') }}
              </div>
            </div>
            <el-switch v-model="form.auto_credits_enabled" :aria-label="t('settings.autoCreditsTitle')" />
          </div>
        </div>
      </el-card>
    </el-form>
  </div>
</template>

<style scoped>
.cxh-settings-page { min-height: 240px; }
.cxh-header-btns { display: flex; gap: 10px; }
.cxh-settings-stack { display: flex; flex-direction: column; gap: 16px; max-width: 960px; }
.cxh-sec-title { font-size: 15px; font-weight: 600; color: var(--cxh-text); }
.cxh-sec-desc { font-size: 12.5px; color: var(--cxh-muted); margin-bottom: 12px; line-height: 1.5; }
.cxh-switch-list { display: flex; flex-direction: column; gap: 16px; }
.cxh-switch-item {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 20px;
  padding-bottom: 14px;
  border-bottom: 1px solid var(--cxh-border-soft);
}
.cxh-switch-item:last-child { border-bottom: none; padding-bottom: 0; }
.cxh-switch-title { font-size: 14px; font-weight: 600; color: var(--cxh-text); }
.cxh-switch-desc { margin-top: 4px; font-size: 12.5px; color: var(--cxh-muted); line-height: 1.55; }
.cxh-timezone-row {
  margin-top: 16px;
  padding-top: 14px;
  border-top: 1px solid var(--cxh-border-soft);
}
.cxh-timezone-row .cxh-switch-desc { margin-bottom: 10px; }
.cxh-sub-field {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 16px;
  padding: 10px 14px;
  background: var(--cxh-surface-soft);
  border: 1px solid var(--cxh-border);
  border-radius: 8px;
}
.cxh-sub-label { font-size: 13px; font-weight: 500; color: var(--cxh-text-secondary); }
.cxh-threshold-box {
  padding: 12px 14px;
  background: var(--cxh-surface-soft);
  border: 1px solid var(--cxh-border);
  border-radius: 8px;
}
.cxh-threshold-controls { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; }
.cxh-rule-preview { margin-top: 8px; font-size: 12px; color: var(--cxh-accent-text); }
</style>
