<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import { ElMessage } from 'element-plus'
import { updateAccount } from '@/api/hub'
import type { AutoMode, GptAccount, ThresholdDir, UpdateAccountPayload } from '@/api/types'
import { ProxyTestBox } from '@subhub/web-kit'
import { t, testProxy } from '@/kit'
import { formatAccountLabel } from '@/utils/format'
import { CODEX_OFFICIAL_VERSION } from '@/utils/presets'
import AccountTimezoneFields from './AccountTimezoneFields.vue'
import ClientIdentityFields from './ClientIdentityFields.vue'

const props = defineProps<{
  visible: boolean
  account: GptAccount | null
}>()

const emit = defineEmits<{
  (e: 'update:visible', val: boolean): void
  (e: 'saved'): void
}>()

type ProxyEditMode = 'keep' | 'replace' | 'clear'

const saving = ref(false)
const dialogTitle = computed(() =>
  props.account
    ? t('accountEdit.titleWithAccount', {
        id: props.account.id,
        name: formatAccountLabel(props.account)
      })
    : t('accountEdit.titleFallback')
)
const autoModeOptions = computed<{ value: AutoMode; label: string }[]>(() => [
  { value: 'inherit', label: t('common.followGlobal') },
  { value: 'on', label: t('common.on') },
  { value: 'off', label: t('common.off') }
])
const proxyMode = ref<ProxyEditMode>('keep')

const form = reactive({
  name: '',
  proxy_url: '',
  originator: '',
  user_agent: '',
  auto_reset_mode: 'inherit' as AutoMode,
  auto_reset_threshold_dir: '' as ThresholdDir | '',
  auto_reset_days: null as number | null,
  auto_credits_mode: 'inherit' as AutoMode,
  telemetry_mode: 'inherit' as AutoMode,
  timezone: 'proxy'
})

watch(
  () => [props.visible, props.account] as const,
  ([vis, acc]) => {
    if (!vis || !acc) return
    form.name = acc.name
    form.proxy_url = ''
    form.originator = acc.originator
    form.user_agent = acc.user_agent
    form.auto_reset_mode = acc.auto_reset_mode
    form.auto_reset_threshold_dir = acc.auto_reset_threshold_dir
    form.auto_reset_days = acc.auto_reset_days
    form.auto_credits_mode = acc.auto_credits_mode
    form.telemetry_mode = acc.telemetry_mode
    form.timezone = acc.timezone
    proxyMode.value = 'keep'
  },
  { immediate: true }
)

/** Only what was changed, so that saving never overwrites what another administrator did meanwhile. */
function buildPayload(account: GptAccount): UpdateAccountPayload {
  const payload: UpdateAccountPayload = {}
  const name = form.name.trim()
  if (name !== account.name) payload.name = name
  if (proxyMode.value === 'replace') payload.proxy_url = form.proxy_url.trim()
  if (proxyMode.value === 'clear') payload.proxy_url = ''
  // Originator and User-Agent describe one client, so they are saved together.
  const originator = form.originator.trim()
  const userAgent = form.user_agent.trim()
  if (originator !== account.originator || userAgent !== account.user_agent) {
    Object.assign(payload, { originator, user_agent: userAgent })
  }
  if (form.auto_credits_mode !== account.auto_credits_mode) payload.auto_credits_mode = form.auto_credits_mode
  if (form.telemetry_mode !== account.telemetry_mode) payload.telemetry_mode = form.telemetry_mode
  if (form.timezone !== account.timezone) payload.timezone = form.timezone
  if (form.auto_reset_mode !== account.auto_reset_mode) payload.auto_reset_mode = form.auto_reset_mode
  if (form.auto_reset_mode !== 'off') {
    // A cleared number field reports undefined; null follows the global value again.
    const days = form.auto_reset_days ?? null
    if (days !== account.auto_reset_days) payload.auto_reset_days = days
    if (form.auto_reset_threshold_dir !== account.auto_reset_threshold_dir) {
      payload.auto_reset_threshold_dir = form.auto_reset_threshold_dir
    }
  }
  return payload
}

async function handleSave() {
  if (!props.account) return
  if (proxyMode.value === 'replace' && !form.proxy_url.trim()) {
    ElMessage.warning(t('accountEdit.proxyRequiredWarn'))
    return
  }
  if (!form.timezone) {
    ElMessage.warning(t('accountEdit.timezoneRequiredWarn'))
    return
  }

  const payload = buildPayload(props.account)
  saving.value = true
  try {
    if (Object.keys(payload).length > 0) await updateAccount(props.account.id, payload)
    ElMessage.success(t('accountEdit.savedToast'))
    emit('saved')
    emit('update:visible', false)
  } catch {
    // Error message handled by client
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <el-dialog
    :model-value="visible"
    :title="dialogTitle"
    width="620px"
    destroy-on-close
    @update:model-value="(v: boolean) => emit('update:visible', v)"
  >
    <el-form label-position="top" :model="form">
      <el-form-item :label="t('accountEdit.nameLabel')">
        <el-input v-model="form.name" :placeholder="t('accountEdit.namePlaceholder')" clearable />
      </el-form-item>

      <el-form-item :label="t('accountEdit.proxyLabel')">
        <div class="cxh-proxy-edit-box">
          <div class="cxh-current-proxy">
            {{ t('accountEdit.currentProxy') }}
            <code class="cxh-mono">{{ account?.proxy_display || t('common.directUnset') }}</code>
          </div>
          <el-radio-group v-model="proxyMode" size="small">
            <el-radio-button value="keep">{{ t('accountEdit.proxyKeep') }}</el-radio-button>
            <el-radio-button value="replace">{{ t('accountEdit.proxyReplace') }}</el-radio-button>
            <el-radio-button value="clear">{{ t('accountEdit.proxyClear') }}</el-radio-button>
          </el-radio-group>
          <el-input
            v-if="proxyMode === 'replace'"
            v-model="form.proxy_url"
            class="cxh-mt-8"
            :placeholder="t('accountEdit.proxyPlaceholder')"
            clearable
          />
          <ProxyTestBox
            :proxy-url="proxyMode === 'replace' ? form.proxy_url : ''"
            :account-id="proxyMode === 'keep' ? account?.id : undefined"
            :has-saved-proxy="Boolean(account?.proxy_display)"
            :clear-proxy="proxyMode === 'clear'"
            :test-fn="testProxy"
          />
        </div>
      </el-form-item>

      <el-form-item :label="t('identity.presetLabel', { version: CODEX_OFFICIAL_VERSION })">
        <ClientIdentityFields
          v-model:originator="form.originator"
          v-model:user-agent="form.user_agent"
        />
      </el-form-item>

      <el-form-item :label="t('timezone.label')">
        <AccountTimezoneFields v-model="form.timezone" :account="account" />
      </el-form-item>

      <el-form-item :label="t('settings.sessionKeepaliveTitle')">
        <el-radio-group v-model="form.telemetry_mode" size="small">
          <el-radio-button v-for="opt in autoModeOptions" :key="opt.value" :value="opt.value">
            {{ opt.label }}
          </el-radio-button>
        </el-radio-group>
      </el-form-item>

      <div class="cxh-two-col">
        <el-form-item :label="t('settings.autoResetTitle')">
          <el-radio-group v-model="form.auto_reset_mode" size="small">
            <el-radio-button v-for="opt in autoModeOptions" :key="opt.value" :value="opt.value">
              {{ opt.label }}
            </el-radio-button>
          </el-radio-group>
        </el-form-item>

        <el-form-item :label="t('settings.autoCreditsTitle')">
          <el-radio-group v-model="form.auto_credits_mode" size="small">
            <el-radio-button v-for="opt in autoModeOptions" :key="opt.value" :value="opt.value">
              {{ opt.label }}
            </el-radio-button>
          </el-radio-group>
        </el-form-item>
      </div>

      <el-form-item
        v-if="form.auto_reset_mode !== 'off'"
        :label="t('accountEdit.resetOverrideLabel')"
      >
        <div class="cxh-proxy-edit-box cxh-reset-override-row">
          <el-select
            v-model="form.auto_reset_threshold_dir"
            :placeholder="t('accountEdit.dirFollowPlaceholder')"
            style="width: 190px"
          >
            <el-option :label="t('accountEdit.dirFollowOption')" value="" />
            <el-option :label="t('settings.dirGteOption')" value="gte" />
            <el-option :label="t('settings.dirLteOption')" value="lte" />
          </el-select>
          <el-input-number
            v-model="form.auto_reset_days"
            :min="0"
            :max="7"
            :step="0.5"
            :precision="1"
            :placeholder="t('common.followGlobal')"
            style="width: 180px"
          />
          <span class="cxh-override-unit">{{ t('accountEdit.daysUnitRange') }}</span>
          <el-button
            v-if="form.auto_reset_days !== null"
            size="small"
            link
            type="primary"
            @click="form.auto_reset_days = null"
          >
            {{ t('accountEdit.restoreGlobalDays') }}
          </el-button>
        </div>
      </el-form-item>
    </el-form>

    <template #footer>
      <el-button @click="emit('update:visible', false)">{{ t('common.cancel') }}</el-button>
      <el-button type="primary" :loading="saving" @click="handleSave">{{ t('common.save') }}</el-button>
    </template>
  </el-dialog>
</template>

<style scoped>
.cxh-two-col {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 16px;
}

.cxh-proxy-edit-box {
  width: 100%;
  padding: 10px 12px;
  border-radius: 8px;
  background: var(--cxh-code-bg);
  border: 1px solid var(--cxh-code-border);
}

.cxh-current-proxy {
  font-size: 12px;
  color: var(--cxh-text-secondary);
  margin-bottom: 8px;
}

.cxh-mt-8 {
  margin-top: 8px;
}

.cxh-reset-override-row {
  display: flex;
  align-items: center;
  gap: 10px;
  flex-wrap: wrap;
}

.cxh-override-unit {
  font-size: 12px;
  color: var(--cxh-muted);
}
</style>
