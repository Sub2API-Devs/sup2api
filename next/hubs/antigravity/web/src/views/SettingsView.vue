<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { ElMessage } from 'element-plus'
import { Check, RefreshLeft } from '@element-plus/icons-vue'
import { fetchHubSettings, saveHubSettings } from '@/api/hub'
import type { HubSettings } from '@/api/types'
import SettingRow from '@/components/SettingRow.vue'
import { t, useCurrentUser } from '@/kit'

const { isViewer } = useCurrentUser()
const loading = ref(false)
const loadFailed = ref(false)
const saving = ref(false)
/** Null until the Hub's settings are known: saving replaces all of them, so there is nothing to edit before. */
const form = ref<HubSettings | null>(null)

const locked = computed(() => isViewer.value || loading.value || saving.value || !form.value)

/** 0 turns these off; other values have limits. */
function rangeError(value: number, field: string, min: number, max: number): string {
  return value === 0 || (value >= min && value <= max) ? '' : t('settings.outOfRange', { field, min, max })
}
const idleError = computed(() =>
  form.value ? rangeError(form.value.session_idle_timeout_sec, t('settings.idleTimeout'), 60, 86400) : ''
)
const recycleError = computed(() =>
  form.value ? rangeError(form.value.session_recycle_turns, t('settings.recycleTurns'), 20, 100000) : ''
)

async function load() {
  loading.value = true
  loadFailed.value = false
  try {
    form.value = await fetchHubSettings()
  } catch {
    form.value = null
    loadFailed.value = true
  } finally {
    loading.value = false
  }
}

onMounted(load)

async function handleSave() {
  if (!form.value) return
  const problem = idleError.value || recycleError.value
  if (problem) {
    ElMessage.warning(problem)
    return
  }
  saving.value = true
  try {
    form.value = await saveHubSettings(form.value)
    ElMessage.success(t('settings.savedToast'))
  } catch {
    // Handled by apiRequest; the edits stay for another try.
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <div v-loading="loading" class="agh-settings">
    <div class="cxh-page-header">
      <div>
        <h2 class="cxh-page-title">{{ t('settings.title') }}</h2>
        <p class="cxh-page-subtitle">{{ t('settings.subtitle') }}</p>
      </div>
      <div>
        <el-button :icon="RefreshLeft" :disabled="locked" data-testid="btn-discard" @click="load">{{ t('settings.discard') }}</el-button>
        <el-button type="primary" :icon="Check" :loading="saving" :disabled="locked" data-testid="btn-save" @click="handleSave">
          {{ t('settings.save') }}
        </el-button>
      </div>
    </div>

    <el-alert v-if="loadFailed" type="error" show-icon :closable="false" :title="t('settings.loadFailed')">
      <el-button size="small" data-testid="btn-retry" @click="load">{{ t('settings.retry') }}</el-button>
    </el-alert>

    <el-form v-if="form" :disabled="locked" class="agh-sections" @submit.prevent>
      <el-card shadow="never" class="cxh-card" :header="t('settings.secUpstream')">
        <SettingRow :label="t('settings.engine')" :description="t('settings.engineDesc')">
          <el-select v-model="form.upstream_engine" :aria-label="t('settings.engine')">
            <el-option value="auto" :label="t('settings.engineAuto')" />
            <el-option value="acp" :label="t('settings.engineAcp')" />
            <el-option value="utls" :label="t('settings.engineUtls')" />
          </el-select>
        </SettingRow>
        <SettingRow :label="t('settings.agyBin')" :description="t('settings.agyBinDesc')">
          <el-input :model-value="form.agy_bin" disabled class="cxh-mono" :aria-label="t('settings.agyBin')" />
        </SettingRow>
        <SettingRow :label="t('settings.baseUrl')" :description="t('settings.baseUrlDesc')">
          <el-input v-model.trim="form.upstream_base_url" class="cxh-mono" :aria-label="t('settings.baseUrl')" />
        </SettingRow>
        <SettingRow :label="t('settings.fallbackProject')" :description="t('settings.fallbackProjectDesc')">
          <el-input v-model.trim="form.fallback_project_id" class="cxh-mono" :aria-label="t('settings.fallbackProject')" />
        </SettingRow>
        <SettingRow :label="t('settings.persona')" :description="t('settings.personaDesc')">
          <el-select v-model="form.client_persona" :aria-label="t('settings.persona')">
            <el-option value="cli" :label="t('settings.personaCli')" />
            <el-option value="hub" :label="t('settings.personaHub')" />
          </el-select>
        </SettingRow>
        <SettingRow :label="t('settings.clientVersion')" :description="t('settings.clientVersionDesc')">
          <el-input v-model.trim="form.client_version" class="cxh-mono" :aria-label="t('settings.clientVersion')" />
        </SettingRow>
        <SettingRow :label="t('settings.utlsProfile')" :description="t('settings.utlsProfileDesc')">
          <el-select v-model="form.utls_profile" :aria-label="t('settings.utlsProfile')">
            <el-option value="golang" label="Go" />
            <el-option value="chrome" label="Chrome" />
            <el-option value="randomized" :label="t('settings.profileRandomized')" />
          </el-select>
        </SettingRow>
        <SettingRow :label="t('settings.http2')" :description="t('settings.http2Desc')">
          <el-switch v-model="form.utls_http2" :aria-label="t('settings.http2')" />
        </SettingRow>
        <SettingRow :label="t('settings.idleTimeout')" :description="t('settings.idleTimeoutDesc')" :error="idleError">
          <el-input-number v-model="form.session_idle_timeout_sec" :min="0" :max="86400" :step="60" :precision="0" value-on-clear="min" :aria-label="t('settings.idleTimeout')" />
        </SettingRow>
        <SettingRow :label="t('settings.maxSessions')" :description="t('settings.maxSessionsDesc')">
          <el-input-number v-model="form.max_active_sessions" :min="0" :max="10000" :precision="0" value-on-clear="min" :aria-label="t('settings.maxSessions')" />
        </SettingRow>
        <SettingRow :label="t('settings.recycleTurns')" :description="t('settings.recycleTurnsDesc')" :error="recycleError">
          <el-input-number v-model="form.session_recycle_turns" :min="0" :max="100000" :step="10" :precision="0" value-on-clear="min" :aria-label="t('settings.recycleTurns')" />
        </SettingRow>
      </el-card>

      <el-card shadow="never" class="cxh-card" :header="t('settings.secEgress')">
        <SettingRow :label="t('settings.requireProxy')" :description="t('settings.requireProxyDesc')">
          <el-switch v-model="form.require_proxy" :aria-label="t('settings.requireProxy')" />
        </SettingRow>
        <SettingRow :label="t('settings.verifyOnLogin')" :description="t('settings.verifyOnLoginDesc')">
          <el-switch v-model="form.verify_egress_on_login" :aria-label="t('settings.verifyOnLogin')" />
        </SettingRow>
        <SettingRow :label="t('settings.blockIdc')" :description="t('settings.blockIdcDesc')">
          <el-switch v-model="form.block_datacenter_asn" :aria-label="t('settings.blockIdc')" />
        </SettingRow>
        <SettingRow :label="t('settings.blockSubnet')" :description="t('settings.blockSubnetDesc')">
          <el-switch v-model="form.block_same_subnet24" :aria-label="t('settings.blockSubnet')" />
        </SettingRow>
        <SettingRow :label="t('settings.blockTainted')" :description="t('settings.blockTaintedDesc')">
          <el-switch v-model="form.block_tainted_ip" :aria-label="t('settings.blockTainted')" />
        </SettingRow>
        <SettingRow :label="t('settings.blockShared')" :description="t('settings.blockSharedDesc')">
          <el-switch v-model="form.block_shared_egress" :aria-label="t('settings.blockShared')" />
        </SettingRow>
        <SettingRow :label="t('settings.riskyHosts')" :description="t('settings.riskyHostsDesc')">
          <el-select
            v-model="form.high_risk_proxy_hosts"
            multiple
            filterable
            allow-create
            default-first-option
            :reserve-keyword="false"
            :placeholder="t('settings.riskyHostsPlaceholder')"
            :aria-label="t('settings.riskyHosts')"
          >
            <el-option v-for="host in form.high_risk_proxy_hosts" :key="host" :label="host" :value="host" />
          </el-select>
        </SettingRow>
        <SettingRow :label="t('settings.checkUrl')" :description="t('settings.checkUrlDesc')">
          <el-input v-model.trim="form.egress_check_url" class="cxh-mono" :aria-label="t('settings.checkUrl')" />
        </SettingRow>
      </el-card>

      <el-card shadow="never" class="cxh-card" :header="t('settings.secQuota')">
        <SettingRow :label="t('settings.quotaGate')" :description="t('settings.quotaGateDesc')">
          <el-switch v-model="form.quota_gate_enabled" :aria-label="t('settings.quotaGate')" />
        </SettingRow>
        <SettingRow :label="t('settings.minRemaining')" :description="t('settings.minRemainingDesc')">
          <el-input-number v-model="form.min_remaining_fraction" :min="0" :max="1" :step="0.01" value-on-clear="min" :aria-label="t('settings.minRemaining')" />
        </SettingRow>
        <SettingRow :label="t('settings.blockFamily')" :description="t('settings.blockFamilyDesc')">
          <el-switch v-model="form.block_banned_family_group" :aria-label="t('settings.blockFamily')" />
        </SettingRow>
      </el-card>

      <el-card shadow="never" class="cxh-card" :header="t('settings.secRequest')">
        <SettingRow :label="t('settings.normalize')" :description="t('settings.normalizeDesc')">
          <el-switch v-model="form.normalize_requests" :aria-label="t('settings.normalize')" />
        </SettingRow>
        <SettingRow :label="t('settings.stripBilling')" :description="t('settings.stripBillingDesc')">
          <el-switch v-model="form.strip_billing_headers" :aria-label="t('settings.stripBilling')" />
        </SettingRow>
        <SettingRow :label="t('settings.gzipMin')" :description="t('settings.gzipMinDesc')">
          <el-input-number v-model="form.gzip_request_min_bytes" :min="0" :max="134217728" :step="1024" :precision="0" value-on-clear="min" :aria-label="t('settings.gzipMin')" />
        </SettingRow>
      </el-card>
    </el-form>
  </div>
</template>

<style scoped>
.agh-settings { min-height: 240px; }
.agh-sections { display: flex; flex-direction: column; gap: 16px; max-width: 980px; }
.agh-sections :deep(.el-card__header) { font-size: 15px; font-weight: 600; color: var(--cxh-text); }
</style>
