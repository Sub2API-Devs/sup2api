<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import { ElMessage } from 'element-plus'
import { updateAccount } from '@/api/hub'
import type { AutoMode, GptAccount, ThresholdDir, UpdateAccountPayload } from '@/api/types'
import { usePreferences } from '@/composables/usePreferences'
import { ACCOUNT_STATUSES, formatAccountLabel, formatStatusMeta } from '@/utils/format'
import { CODEX_OFFICIAL_VERSION } from '@/utils/presets'
import ClientIdentityFields from './ClientIdentityFields.vue'

const props = defineProps<{
  visible: boolean
  account: GptAccount | null
}>()

const emit = defineEmits<{
  (e: 'update:visible', val: boolean): void
  (e: 'saved', acc: GptAccount): void
}>()

const { t } = usePreferences()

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
  status: 'active',
  proxy_url: '',
  originator: '',
  user_agent: '',
  auto_reset_mode: 'inherit' as AutoMode,
  auto_reset_threshold_dir: '' as ThresholdDir | '',
  auto_reset_days: null as number | null,
  auto_credits_mode: 'inherit' as AutoMode
})

watch(
  () => [props.visible, props.account] as const,
  ([vis, acc]) => {
    if (!vis || !acc) return
    form.name = acc.name
    form.status = acc.status || 'active'
    form.proxy_url = ''
    form.originator = acc.originator || ''
    form.user_agent = acc.user_agent || ''
    form.auto_reset_mode = acc.auto_reset_mode || 'inherit'
    form.auto_reset_threshold_dir = acc.auto_reset_threshold_dir || ''
    form.auto_reset_days =
      typeof acc.auto_reset_days === 'number' && Number.isFinite(acc.auto_reset_days)
        ? acc.auto_reset_days
        : null
    form.auto_credits_mode = acc.auto_credits_mode || 'inherit'
    proxyMode.value = 'keep'
  },
  { immediate: true }
)

async function handleSave() {
  if (!props.account) return
  if (proxyMode.value === 'replace' && !form.proxy_url.trim()) {
    ElMessage.warning(t('accountEdit.proxyRequiredWarn'))
    return
  }

  const payload: UpdateAccountPayload = {
    name: form.name.trim(),
    status: form.status,
    originator: form.originator.trim(),
    user_agent: form.user_agent.trim(),
    auto_reset_mode: form.auto_reset_mode,
    auto_credits_mode: form.auto_credits_mode
  }
  if (form.auto_reset_mode !== 'off') {
    payload.auto_reset_threshold_dir = form.auto_reset_threshold_dir
    payload.auto_reset_days =
      typeof form.auto_reset_days === 'number' && Number.isFinite(form.auto_reset_days)
        ? form.auto_reset_days
        : null
  }
  if (proxyMode.value === 'replace') {
    payload.proxy_url = form.proxy_url.trim()
  } else if (proxyMode.value === 'clear') {
    payload.proxy_url = ''
  }

  saving.value = true
  try {
    const updated = await updateAccount(props.account.id, payload)
    ElMessage.success(t('accountEdit.savedToast'))
    emit('saved', updated)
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
      <div class="cxh-two-col">
        <el-form-item :label="t('accountEdit.nameLabel')">
          <el-input v-model="form.name" :placeholder="t('accountEdit.namePlaceholder')" clearable />
        </el-form-item>

        <el-form-item :label="t('accountEdit.statusLabel')">
          <el-select v-model="form.status" style="width: 100%">
            <el-option
              v-for="status in ACCOUNT_STATUSES"
              :key="status"
              :label="formatStatusMeta(status).label"
              :value="status"
            />
          </el-select>
        </el-form-item>
      </div>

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
        </div>
      </el-form-item>

      <el-form-item :label="t('identity.presetLabel', { version: CODEX_OFFICIAL_VERSION })">
        <ClientIdentityFields
          v-model:originator="form.originator"
          v-model:user-agent="form.user_agent"
          inherit-from="global"
        />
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
