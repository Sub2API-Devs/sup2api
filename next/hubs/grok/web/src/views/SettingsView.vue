<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { ElMessage } from 'element-plus'
import { Check, RefreshLeft } from '@element-plus/icons-vue'
import { DEFAULT_HUB_SETTINGS, fetchHubSettings, saveHubSettings } from '@/api/hub'
import type { LoadedHubSettings } from '@/api/types'
import BaseUrlSelect from '@/components/BaseUrlSelect.vue'
import ClientIdentityFields from '@/components/ClientIdentityFields.vue'
import { t, useCurrentUser } from '@/kit'
import { baseUrlError, pickIdentity } from '@/utils/identity'

const { isViewer } = useCurrentUser()
const loading = ref(false)
const saving = ref(false)
const loadFailed = ref(false)
/** Null until the current settings are known: saving replaces every setting, so nothing is editable before. */
const loaded = ref<LoadedHubSettings | null>(null)
const form = ref({ ...DEFAULT_HUB_SETTINGS })

const locked = computed(() => isViewer.value || !loaded.value || saving.value)
const urlError = computed(() => baseUrlError(form.value.default_base_url, loaded.value?.settings.default_base_url))
const identity = computed({
  get: () => pickIdentity(form.value),
  set: (value) => Object.assign(form.value, value)
})

function show(settings: LoadedHubSettings) {
  loaded.value = settings
  form.value = { ...settings.settings }
}

async function load() {
  loading.value = true
  loadFailed.value = false
  try {
    show(await fetchHubSettings())
  } catch {
    loadFailed.value = true
  } finally {
    loading.value = false
  }
}

onMounted(load)

function handleRestoreDefaults() {
  form.value = { ...DEFAULT_HUB_SETTINGS }
  ElMessage.info(t('settings.restoredToast'))
}

async function handleSave() {
  if (locked.value || urlError.value) return
  saving.value = true
  try {
    show(await saveHubSettings(form.value))
    ElMessage.success(t('settings.savedToast'))
  } catch {
    // Shown by apiRequest
  } finally {
    saving.value = false
  }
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
      <el-button size="small" data-testid="btn-reload-settings" @click="load">{{ t('settings.reloadBtn') }}</el-button>
    </el-alert>

    <el-form v-if="loaded" label-position="top" :disabled="locked" class="cxh-settings-stack" @submit.prevent>
      <el-card shadow="never" class="cxh-card">
        <template #header><b>{{ t('settings.identityTitle') }}</b></template>
        <p class="cxh-section-desc">{{ t('settings.identityDesc') }}</p>
        <el-form-item :label="t('identity.label')">
          <ClientIdentityFields v-model="identity" inherit-from="default" :fallback="loaded.fallback" />
        </el-form-item>
        <el-form-item :label="t('settings.baseUrlLabel')" :error="urlError">
          <BaseUrlSelect v-model="form.default_base_url" />
        </el-form-item>
      </el-card>

      <el-card shadow="never" class="cxh-card">
        <template #header><b>{{ t('settings.sessionTitle') }}</b></template>
        <el-form-item :label="t('settings.poolSizeLabel')">
          <el-input-number
            v-model="form.session_pool_size"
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
            v-model="form.session_ttl_minutes"
            :min="5"
            :max="1440"
            :precision="0"
            :value-on-clear="DEFAULT_HUB_SETTINGS.session_ttl_minutes"
            data-testid="session-ttl"
          />
          <div class="cxh-field-hint">{{ t('settings.ttlHint') }}</div>
        </el-form-item>
        <el-form-item :label="t('settings.refreshLabel')">
          <el-switch v-model="form.proactive_refresh_enabled" :aria-label="t('settings.refreshLabel')" data-testid="proactive-refresh" />
          <div class="cxh-field-hint">{{ t('settings.refreshHint') }}</div>
        </el-form-item>
        <el-form-item :label="t('settings.compressionLabel')">
          <el-switch v-model="form.request_compression_enabled" :aria-label="t('settings.compressionLabel')" data-testid="request-compression" />
          <div class="cxh-field-hint">{{ t('settings.compressionHint') }}</div>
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
