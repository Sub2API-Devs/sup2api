<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import { ElMessage } from 'element-plus'
import { AccountKeyResultBox, ExternalLink } from '@subhub/web-kit'
import type { AuthCommonFields, AuthCompleteResult, HubAccount } from '@/api/types'
import { t } from '@/kit'
import { accountLabel, planTag } from '@/utils/format'
import AuthImportTab from './auth/AuthImportTab.vue'
import AuthOAuthTab from './auth/AuthOAuthTab.vue'
import ProxyField from './ProxyField.vue'

const visible = defineModel<boolean>('visible', { required: true })
/** The account to authorize again; none creates one. */
const props = defineProps<{ account: HubAccount | null }>()
const emit = defineEmits<{ (e: 'completed'): void }>()

const activeTab = ref('oauth')
const result = ref<AuthCompleteResult | null>(null)
const form = reactive({ name: '', proxy: '', clearProxy: false })

const title = computed(() =>
  props.account ? t('auth.reauthTitle', { name: accountLabel(props.account) }) : t('auth.createTitle')
)
const proxyPlaceholder = computed(() =>
  props.account?.has_proxy ? t('auth.proxyKeep', { proxy: props.account.proxy_display }) : t('auth.proxyPlaceholder')
)

const commonFields = computed<AuthCommonFields>(() => {
  const fields: AuthCommonFields = {}
  const name = form.name.trim()
  const proxy = form.proxy.trim()
  if (name) fields.name = name
  if (form.clearProxy) fields.clear_proxy = true
  else if (proxy) fields.proxy_url = proxy
  if (props.account) fields.account_id = props.account.id
  return fields
})

function reset() {
  result.value = null
  activeTab.value = 'oauth'
  Object.assign(form, { name: props.account?.name ?? '', proxy: '', clearProxy: false })
}

watch(
  visible,
  (shown) => {
    if (shown) reset()
    // Forgets the plaintext key however the dialog is closed; the rest stays while it fades out.
    else if (result.value) result.value = { ...result.value, account_api_key: '' }
  },
  { immediate: true }
)

function handleCompleted(completed: AuthCompleteResult) {
  result.value = completed
  ElMessage.success(t('auth.successToast'))
  emit('completed')
}
</script>

<template>
  <!-- The new key is shown only once: a click beside the dialog must not lose it. -->
  <el-dialog v-model="visible" :title="title" width="min(700px, 94vw)" :close-on-click-modal="false" destroy-on-close>
    <div v-if="result" data-testid="auth-result">
      <AccountKeyResultBox
        :account="result.account"
        v-bind="planTag(result.account)"
        :account-api-key="result.account_api_key"
        :is-reauth="Boolean(account)"
      />
      <el-alert v-if="result.account.verify_url" type="warning" show-icon :closable="false" class="agh-verify" :title="t('accounts.verifyTag')">
        <p>{{ t('auth.needsVerification') }}</p>
        <ExternalLink :url="result.account.verify_url" :label="t('accounts.verifyBtn')" type="warning" />
      </el-alert>
    </div>

    <template v-else>
      <el-form label-position="top" @submit.prevent>
        <el-form-item :label="t('auth.nameLabel')">
          <el-input v-model="form.name" :placeholder="t('auth.namePlaceholder')" clearable data-testid="input-name" />
        </el-form-item>
        <el-form-item :label="t('auth.proxyLabel')">
          <ProxyField
            v-model="form.proxy"
            :placeholder="proxyPlaceholder"
            :account-id="account?.id"
            :has-saved-proxy="account?.has_proxy"
            :clear-proxy="form.clearProxy"
          />
          <el-checkbox v-if="account?.has_proxy" v-model="form.clearProxy" data-testid="check-clear-proxy">
            {{ t('auth.clearProxy') }}
          </el-checkbox>
        </el-form-item>
      </el-form>

      <el-tabs v-model="activeTab">
        <el-tab-pane :label="t('auth.tabOAuth')" name="oauth">
          <AuthOAuthTab :common-fields="commonFields" @completed="handleCompleted" />
        </el-tab-pane>
        <el-tab-pane :label="t('auth.tabImport')" name="import">
          <AuthImportTab :common-fields="commonFields" @completed="handleCompleted" />
        </el-tab-pane>
      </el-tabs>
    </template>

    <template #footer>
      <template v-if="result">
        <el-button v-if="!account" data-testid="btn-add-another" @click="reset">{{ t('auth.addAnother') }}</el-button>
        <el-button type="primary" @click="visible = false">{{ t('auth.finish') }}</el-button>
      </template>
      <el-button v-else @click="visible = false">{{ t('common.close') }}</el-button>
    </template>
  </el-dialog>
</template>

<style scoped>
.agh-verify { margin-top: 12px; }
.agh-verify p { margin: 0 0 8px; }
</style>
