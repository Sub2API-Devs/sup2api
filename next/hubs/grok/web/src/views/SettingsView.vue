<script setup lang="ts">
import { computed } from 'vue'
import { ElMessage } from 'element-plus'
import { Check, RefreshLeft } from '@element-plus/icons-vue'
import { useHubSettings } from '@subhub/web-kit'
import { DEFAULT_HUB_SETTINGS, fetchHubSettings, saveHubSettings } from '@/api/hub'
import BaseUrlSelect from '@/components/BaseUrlSelect.vue'
import ClientIdentityFields from '@/components/ClientIdentityFields.vue'
import { t } from '@/kit'
import { baseUrlError, emptyIdentity, pickIdentity } from '@/utils/identity'

const { loading, loadFailed, saving, loaded, form, locked, reload, submit } = useHubSettings({
  load: () => fetchHubSettings(),
  save: ({ settings }) => saveHubSettings(settings)
})

const urlError = computed(() =>
  baseUrlError(form.value?.settings.default_base_url ?? '', loaded.value?.settings.default_base_url)
)
const identity = computed({
  get: () => (form.value ? pickIdentity(form.value.settings) : emptyIdentity()),
  set: (value) => {
    if (form.value) Object.assign(form.value.settings, value)
  }
})

function handleRestoreDefaults() {
  if (form.value) form.value.settings = { ...DEFAULT_HUB_SETTINGS }
  ElMessage.info(t('settings.restoredToast'))
}

async function handleSave() {
  if (!urlError.value && (await submit())) ElMessage.success(t('settings.savedToast'))
}
</script>

<template>
  <div v-loading="loading" class="cxh-settings">
    <div class="cxh-page-header">
      <div>
        <h2 class="cxh-page-title">{{ t('settings.title') }}</h2>
        <p class="cxh-page-subtitle">{{ t('settings.subtitle') }}</p>
      </div>
      <div>
        <el-button :icon="RefreshLeft" :disabled="locked" data-testid="btn-restore-defaults" @click="handleRestoreDefaults">
          {{ t('settings.restoreBtn') }}
        </el-button>
        <el-button
          type="primary"
          :icon="Check"
          :loading="saving"
          :disabled="locked || Boolean(urlError)"
          data-testid="btn-save-settings"
          @click="handleSave"
        >
          {{ t('settings.saveBtn') }}
        </el-button>
      </div>
    </div>

    <el-alert v-if="loadFailed" type="error" show-icon :closable="false" :title="t('settings.loadFailed')">
      <el-button size="small" data-testid="btn-reload-settings" @click="reload">{{ t('settings.reloadBtn') }}</el-button>
    </el-alert>

    <el-form v-if="form" label-position="top" :disabled="locked" class="cxh-settings-stack" @submit.prevent>
      <el-card shadow="never" class="cxh-card">
        <template #header><b>{{ t('settings.identityTitle') }}</b></template>
        <p class="cxh-section-desc">{{ t('settings.identityDesc') }}</p>
        <el-form-item :label="t('identity.label')">
          <ClientIdentityFields v-model="identity" inherit-from="default" :fallback="form.fallback" />
        </el-form-item>
        <el-form-item :label="t('settings.baseUrlLabel')" :error="urlError">
          <BaseUrlSelect v-model="form.settings.default_base_url" />
        </el-form-item>
      </el-card>

      <el-card shadow="never" class="cxh-card">
        <template #header><b>{{ t('settings.sessionTitle') }}</b></template>
        <el-form-item :label="t('settings.poolSizeLabel')">
          <el-input-number
            v-model="form.settings.session_pool_size"
            :min="0"
            :max="64"
            :precision="0"
            :value-on-clear="DEFAULT_HUB_SETTINGS.session_pool_size"
            data-testid="session-pool-size"
          />
          <div class="cxh-field-hint">{{ t('settings.poolSizeHint') }}</div>
        </el-form-item>
        <el-form-item :label="t('settings.ttlLabel')">
          <el-input-number
            v-model="form.settings.session_ttl_minutes"
            :min="5"
            :max="1440"
            :precision="0"
            :value-on-clear="DEFAULT_HUB_SETTINGS.session_ttl_minutes"
            data-testid="session-ttl"
          />
          <div class="cxh-field-hint">{{ t('settings.ttlHint') }}</div>
        </el-form-item>
        <el-form-item :label="t('settings.refreshLabel')">
          <el-switch v-model="form.settings.proactive_refresh_enabled" :aria-label="t('settings.refreshLabel')" data-testid="proactive-refresh" />
          <div class="cxh-field-hint">{{ t('settings.refreshHint') }}</div>
        </el-form-item>
        <el-form-item :label="t('settings.compressionLabel')">
          <el-switch v-model="form.settings.request_compression_enabled" :aria-label="t('settings.compressionLabel')" data-testid="request-compression" />
          <div class="cxh-field-hint">{{ t('settings.compressionHint') }}</div>
        </el-form-item>
      </el-card>

      <el-card shadow="never" class="cxh-card">
        <template #header><b>{{ t('settings.accessTitle') }}</b></template>
        <el-form-item :label="t('settings.requireProxyLabel')">
          <el-switch v-model="form.settings.require_proxy" :aria-label="t('settings.requireProxyLabel')" data-testid="require-proxy" />
          <div class="cxh-field-hint">{{ t('settings.requireProxyHint') }}</div>
        </el-form-item>
        <el-form-item :label="t('settings.webSsoLabel')">
          <el-switch v-model="form.settings.web_sso_enabled" :aria-label="t('settings.webSsoLabel')" data-testid="web-sso" />
          <div class="cxh-field-hint">{{ t('settings.webSsoHint') }}</div>
        </el-form-item>
      </el-card>
    </el-form>
  </div>
</template>

<style scoped>
.cxh-settings { min-height: 240px; }
.cxh-settings-stack { display: flex; flex-direction: column; gap: 16px; max-width: 960px; }
.cxh-section-desc { margin: 0 0 14px; font-size: 12.5px; line-height: 1.5; color: var(--cxh-muted); }
.cxh-field-hint { width: 100%; margin-top: 4px; font-size: 12px; line-height: 1.5; color: var(--cxh-muted); }
</style>
