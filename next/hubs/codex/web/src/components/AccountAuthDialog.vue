<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import type { AuthCommonFields, AuthCompleteResult, AutoMode, GptAccount } from '@/api/types'
import { AccountKeyResultBox, ProxyTestBox } from '@subhub/web-kit'
import { t, testProxy } from '@/kit'
import { planTagProps } from '@/utils/format'
import { CODEX_OFFICIAL_VERSION } from '@/utils/presets'
import ClientIdentityFields from './ClientIdentityFields.vue'
import AuthOAuthTab from './auth/AuthOAuthTab.vue'
import AuthDeviceTab from './auth/AuthDeviceTab.vue'
import AuthImportTab from './auth/AuthImportTab.vue'

const props = defineProps<{
  visible: boolean
  reauthAccount?: GptAccount | null
}>()

const emit = defineEmits<{
  (e: 'update:visible', val: boolean): void
  (e: 'completed', res: AuthCompleteResult): void
}>()

type AuthTabKey = 'oauth' | 'device' | 'import'

const activeTab = ref<AuthTabKey>('oauth')
const completedResult = ref<AuthCompleteResult | null>(null)
const flowResetNonce = ref(0)

const form = reactive({
  name: '',
  proxy_url: '',
  originator: '',
  user_agent: '',
  telemetry_mode: 'inherit' as AutoMode
})

const autoModeOptions = computed<{ value: AutoMode; label: string }[]>(() => [
  { value: 'inherit', label: t('common.followGlobal') },
  { value: 'on', label: t('common.on') },
  { value: 'off', label: t('common.off') }
])

const isReauth = computed(() => Boolean(props.reauthAccount))

const dialogTitle = computed(() => {
  if (props.reauthAccount) {
    const label = props.reauthAccount.email || props.reauthAccount.name || `#${props.reauthAccount.id}`
    return t('authDialog.reauthTitle', { name: label })
  }
  return t('authDialog.createTitle')
})

const commonFields = computed<AuthCommonFields>(() => {
  const fields: AuthCommonFields = {
    originator: form.originator.trim(),
    user_agent: form.user_agent.trim()
  }
  if (form.name.trim()) fields.name = form.name.trim()
  if (form.proxy_url.trim()) fields.proxy_url = form.proxy_url.trim()
  if (form.telemetry_mode !== 'inherit' || props.reauthAccount) fields.telemetry_mode = form.telemetry_mode
  if (props.reauthAccount) {
    fields.account_id = props.reauthAccount.id
    if (!fields.originator && !fields.user_agent) fields.clear_client_identity = true
  }
  return fields
})

function initForm() {
  completedResult.value = null
  flowResetNonce.value += 1
  if (props.reauthAccount) {
    form.name = props.reauthAccount.name || ''
    form.proxy_url = ''
    form.originator = props.reauthAccount.originator || ''
    form.user_agent = props.reauthAccount.user_agent || ''
    form.telemetry_mode = props.reauthAccount.telemetry_mode || 'inherit'
    activeTab.value = props.reauthAccount.auth_type?.includes('device') ? 'device' : 'oauth'
  } else {
    form.name = ''
    form.proxy_url = ''
    form.originator = ''
    form.user_agent = ''
    form.telemetry_mode = 'inherit'
    activeTab.value = 'oauth'
  }
}

watch(
  () => props.visible,
  (vis) => {
    if (vis) initForm()
    // Forgets the plaintext key however the dialog is closed; the rest stays while it fades out.
    else if (completedResult.value) completedResult.value = { ...completedResult.value, account_api_key: '' }
  }
)

function handleAuthCompleted(res: AuthCompleteResult) {
  const fallbackKey = props.reauthAccount?.account_api_key ?? ''
  const merged: AuthCompleteResult = {
    account: res.account ?? props.reauthAccount ?? null,
    account_api_key: res.account_api_key || fallbackKey
  }
  completedResult.value = merged
  emit('completed', merged)
}

function handleAddAnother() {
  initForm()
}
</script>

<template>
  <el-dialog
    :model-value="visible"
    :title="dialogTitle"
    width="680px"
    destroy-on-close
    :close-on-click-modal="false"
    @update:model-value="(v: boolean) => emit('update:visible', v)"
  >
    <div v-if="completedResult" class="cxh-done-wrap">
      <AccountKeyResultBox
        :account="completedResult.account"
        v-bind="planTagProps(completedResult.account?.plan_type)"
        :account-api-key="completedResult.account_api_key"
        :is-reauth="isReauth"
      />
    </div>

    <div v-else :key="flowResetNonce">
      <el-form label-position="top" :model="form" class="cxh-auth-common-form">
        <div class="cxh-two-col">
          <el-form-item :label="t('authDialog.nameLabel')">
            <el-input v-model="form.name" :placeholder="t('authDialog.namePlaceholder')" clearable />
          </el-form-item>

          <el-form-item :label="t('authDialog.proxyLabel')">
            <el-input
              v-model="form.proxy_url"
              :placeholder="
                reauthAccount?.proxy_display
                  ? t('authDialog.proxyKeepPlaceholder', { proxy: reauthAccount.proxy_display })
                  : t('authDialog.proxyPlaceholder')
              "
              clearable
            />
            <ProxyTestBox
              :proxy-url="form.proxy_url"
              :account-id="reauthAccount?.id"
              :has-saved-proxy="Boolean(reauthAccount?.proxy_display)"
              :test-fn="testProxy"
            />
          </el-form-item>
        </div>

        <el-form-item :label="t('identity.presetLabel', { version: CODEX_OFFICIAL_VERSION })">
          <ClientIdentityFields
            v-model:originator="form.originator"
            v-model:user-agent="form.user_agent"
            inherit-from="global"
          />
        </el-form-item>

        <el-form-item :label="t('settings.sessionKeepaliveTitle')">
          <el-radio-group v-model="form.telemetry_mode" size="small">
            <el-radio-button v-for="opt in autoModeOptions" :key="opt.value" :value="opt.value">
              {{ opt.label }}
            </el-radio-button>
          </el-radio-group>
        </el-form-item>
      </el-form>

      <el-divider class="cxh-auth-divider" />

      <el-tabs v-model="activeTab" type="card">
        <el-tab-pane :label="t('authDialog.tabOAuth')" name="oauth">
          <AuthOAuthTab :common-fields="commonFields" @completed="handleAuthCompleted" />
        </el-tab-pane>

        <el-tab-pane :label="t('authDialog.tabDevice')" name="device">
          <AuthDeviceTab
            :common-fields="commonFields"
            :active="visible"
            @completed="handleAuthCompleted"
          />
        </el-tab-pane>

        <el-tab-pane :label="t('authDialog.tabImport')" name="import">
          <AuthImportTab :common-fields="commonFields" @completed="handleAuthCompleted" />
        </el-tab-pane>
      </el-tabs>
    </div>

    <template #footer>
      <template v-if="completedResult">
        <el-button v-if="!isReauth" @click="handleAddAnother">{{ t('authDialog.addAnotherBtn') }}</el-button>
        <el-button type="primary" @click="emit('update:visible', false)">{{ t('authDialog.finishCloseBtn') }}</el-button>
      </template>
      <template v-else>
        <el-button @click="emit('update:visible', false)">{{ t('common.close') }}</el-button>
      </template>
    </template>
  </el-dialog>
</template>

<style scoped>
.cxh-two-col {
  display: grid;
  grid-template-columns: 1fr 1.25fr;
  gap: 14px;
}

.cxh-auth-common-form :deep(.el-form-item) {
  margin-bottom: 12px;
}

.cxh-auth-divider {
  margin: 8px 0 14px;
}

.cxh-done-wrap {
  padding: 6px 0;
}
</style>
