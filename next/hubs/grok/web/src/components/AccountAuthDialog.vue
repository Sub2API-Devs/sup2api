<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import { AccountKeyResultBox, generateAgentUuidV5, ProxyTestBox } from '@subhub/web-kit'
import { fetchHubSettings, testProxy } from '@/api/hub'
import type { AuthCommonFields, AuthCompleteResult, GrokAccount } from '@/api/types'
import { t } from '@/kit'
import type { ImportedProfile } from '@/utils/credentials'
import { formatAccountLabel, planTagProps } from '@/utils/format'
import {
  agentIdError,
  baseUrlError,
  emptyIdentity,
  isEmptyIdentity,
  pickIdentity,
  trimIdentity
} from '@/utils/identity'
import AgentIdInput from './AgentIdInput.vue'
import BaseUrlSelect from './BaseUrlSelect.vue'
import ClientIdentityFields from './ClientIdentityFields.vue'
import AuthDeviceTab from './auth/AuthDeviceTab.vue'
import AuthImportTab from './auth/AuthImportTab.vue'
import AuthOAuthTab from './auth/AuthOAuthTab.vue'
import AuthSsoTab from './auth/AuthSsoTab.vue'

const props = defineProps<{
  visible: boolean
  reauthAccount?: GrokAccount | null
}>()

const emit = defineEmits<{
  (e: 'update:visible', val: boolean): void
  (e: 'completed'): void
}>()

type AuthTab = 'oauth' | 'device' | 'sso' | 'import'

const TAB_OF_AUTH_TYPE: Record<string, AuthTab> = { grok_device: 'device', grok_sso: 'sso', import: 'import' }

const activeTab = ref<AuthTab>('oauth')
const completed = ref<AuthCompleteResult | null>(null)
/** Remounts the tabs, so that a new round starts without the last one's codes and tokens. */
const round = ref(0)

/** Whether the Hub accepts the cookie of a web login. Off until the settings say otherwise. */
const webSsoEnabled = ref(false)

const form = reactive({ name: '', proxy_url: '', agent_id: '', base_url: '', identity: emptyIdentity() })

function savedTab(): AuthTab {
  const tab = TAB_OF_AUTH_TYPE[props.reauthAccount?.auth_type ?? ''] ?? 'oauth'
  return tab === 'sso' && !webSsoEnabled.value ? 'oauth' : tab
}

async function loadWebSso() {
  webSsoEnabled.value = false
  const enabled = await fetchHubSettings(true).then(
    ({ settings }) => settings.web_sso_enabled,
    () => false
  )
  if (!enabled || !props.visible) return
  webSsoEnabled.value = true
  // Only from the tab that stood in for it: the administrator may have picked another one meanwhile.
  if (activeTab.value === 'oauth') activeTab.value = savedTab()
}

function startRound() {
  const account = props.reauthAccount
  completed.value = null
  round.value += 1
  activeTab.value = savedTab()
  Object.assign(form, {
    name: account?.name ?? '',
    proxy_url: '',
    agent_id: account ? account.agent_id : generateAgentUuidV5(),
    base_url: account?.base_url ?? '',
    identity: account ? pickIdentity(account) : emptyIdentity()
  })
}

watch(
  () => props.visible,
  (visible) => {
    if (visible) {
      void loadWebSso()
      startRound()
    }
    // Forgets the plaintext key however the dialog is closed; the rest stays while it fades out.
    else if (completed.value) completed.value = { ...completed.value, account_api_key: '' }
  },
  { immediate: true }
)

const title = computed(() =>
  props.reauthAccount
    ? t('authDialog.reauthTitle', { name: formatAccountLabel(props.reauthAccount) })
    : t('authDialog.createTitle')
)

const errors = computed(() => ({
  agent_id: agentIdError(form.agent_id, props.reauthAccount?.agent_id),
  base_url: baseUrlError(form.base_url, props.reauthAccount?.base_url)
}))
const invalid = computed(() => Boolean(errors.value.agent_id || errors.value.base_url))

const commonFields = computed<AuthCommonFields>(() => {
  const account = props.reauthAccount
  const identity = trimIdentity(form.identity)
  const fields: AuthCommonFields = { ...identity }
  if (account) {
    fields.account_id = account.id
    if (isEmptyIdentity(identity)) fields.clear_client_identity = true
  }
  const optional = {
    name: form.name.trim(),
    proxy_url: form.proxy_url.trim(),
    // A value being typed must not break the polling of a device code that is already shown.
    agent_id: errors.value.agent_id ? '' : form.agent_id.trim(),
    base_url: errors.value.base_url ? '' : form.base_url.trim()
  }
  for (const [key, value] of Object.entries(optional)) {
    if (value) fields[key as keyof typeof optional] = value
  }
  return fields
})

/** Takes over what an exported account keeps besides its tokens. */
function applyProfile(profile: ImportedProfile) {
  if (profile.agent_id) form.agent_id = profile.agent_id
  if (profile.base_url) form.base_url = profile.base_url
  if (!isEmptyIdentity(profile)) form.identity = pickIdentity(profile)
}

function handleCompleted(res: AuthCompleteResult) {
  completed.value = {
    account: res.account ?? props.reauthAccount ?? null,
    account_api_key: res.account_api_key || (props.reauthAccount?.account_api_key ?? '')
  }
  emit('completed')
}
</script>

<template>
  <el-dialog
    :model-value="visible"
    :title="title"
    width="780px"
    destroy-on-close
    :close-on-click-modal="false"
    @update:model-value="(v: boolean) => emit('update:visible', v)"
  >
    <AccountKeyResultBox
      v-if="completed"
      :account="completed.account"
      v-bind="planTagProps(completed.account?.plan_type)"
      :account-api-key="completed.account_api_key"
      :is-reauth="Boolean(reauthAccount)"
    />

    <div v-else :key="round">
      <el-form label-position="top" class="cxh-common-form" @submit.prevent>
        <div class="cxh-two-col">
          <el-form-item :label="t('account.nameLabel')">
            <el-input v-model="form.name" :placeholder="t('account.namePlaceholder')" data-testid="auth-name" clearable />
          </el-form-item>
          <el-form-item :label="t('account.proxyLabel')">
            <el-input
              v-model="form.proxy_url"
              :placeholder="
                reauthAccount?.proxy_display
                  ? t('authDialog.proxyKeep', { proxy: reauthAccount.proxy_display })
                  : t('account.proxyPlaceholder')
              "
              data-testid="auth-proxy"
              clearable
            />
            <ProxyTestBox
              :proxy-url="form.proxy_url"
              :account-id="reauthAccount?.id"
              :has-saved-proxy="Boolean(reauthAccount?.proxy_display)"
              :test-fn="testProxy"
            />
          </el-form-item>
          <el-form-item :label="t('account.agentIdLabel')" :error="errors.agent_id">
            <AgentIdInput
              v-model="form.agent_id"
              :placeholder="reauthAccount ? t('authDialog.keepCurrent') : t('authDialog.agentIdAuto')"
            />
          </el-form-item>
          <el-form-item :label="t('account.baseUrlLabel')" :error="errors.base_url">
            <BaseUrlSelect
              v-model="form.base_url"
              :placeholder="reauthAccount?.base_url ? t('authDialog.keepCurrent') : t('common.followGlobal')"
              clearable
            />
          </el-form-item>
        </div>
        <el-form-item :label="t('identity.label')">
          <ClientIdentityFields v-model="form.identity" inherit-from="global" />
        </el-form-item>
      </el-form>

      <el-tabs v-model="activeTab" type="card">
        <el-tab-pane :label="t('authDialog.tabOAuth')" name="oauth">
          <AuthOAuthTab :common-fields="commonFields" :disabled="invalid" @completed="handleCompleted" />
        </el-tab-pane>
        <el-tab-pane :label="t('authDialog.tabDevice')" name="device">
          <AuthDeviceTab :common-fields="commonFields" :active="visible" :disabled="invalid" @completed="handleCompleted" />
        </el-tab-pane>
        <el-tab-pane v-if="webSsoEnabled" :label="t('authDialog.tabSso')" name="sso">
          <AuthSsoTab :common-fields="commonFields" :disabled="invalid" @completed="handleCompleted" />
        </el-tab-pane>
        <el-tab-pane :label="t('authDialog.tabImport')" name="import">
          <AuthImportTab :common-fields="commonFields" :disabled="invalid" @profile="applyProfile" @completed="handleCompleted" />
        </el-tab-pane>
      </el-tabs>
    </div>

    <template #footer>
      <template v-if="completed">
        <el-button v-if="!reauthAccount" @click="startRound">{{ t('authDialog.addAnotherBtn') }}</el-button>
        <el-button type="primary" @click="emit('update:visible', false)">{{ t('authDialog.finishBtn') }}</el-button>
      </template>
      <el-button v-else @click="emit('update:visible', false)">{{ t('common.close') }}</el-button>
    </template>
  </el-dialog>
</template>

<style scoped>
.cxh-two-col { display: grid; grid-template-columns: minmax(0, 1.35fr) minmax(0, 1fr); column-gap: 14px; }
.cxh-common-form :deep(.el-form-item) { margin-bottom: 14px; }
@media (max-width: 720px) { .cxh-two-col { grid-template-columns: minmax(0, 1fr); } }
</style>
