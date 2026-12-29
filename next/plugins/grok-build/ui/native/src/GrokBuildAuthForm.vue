<script setup lang="ts">
// The account form: authorizes an account through Grok Hub or binds one the
// hub already has. The form submits the hub's key and id, and of the
// parameters the hub keeps only those that were edited.
import { computed, reactive, ref, watch } from 'vue'
import { nativeAccountFormProps, SAlert, SBadge, SButton, SDescItem, SDescriptions, SSegmented } from '@sub2api/ui'
import GrokAccountParams from './GrokAccountParams.vue'
import GrokDeviceFlow from './GrokDeviceFlow.vue'
import GrokKeyFlow from './GrokKeyFlow.vue'
import GrokOAuthFlow from './GrokOAuthFlow.vue'
import GrokSsoFlow from './GrokSsoFlow.vue'
import {
  changedParams,
  hasAccountKey,
  isLegacyAccount,
  PARAM_FIELDS,
  paramProblem,
  paramsOf,
  strOf,
  submittedModel,
  unclaimedServerErrors,
  type ParamField,
} from './flow'
import {
  errorMessage,
  fetchRemoteAccount,
  importLegacyAccount,
  localizeMessage,
  useGrokBuildHost,
  type AccountParams,
  type AuthorizedAccount,
  type AuthPayload,
  type RemoteAccount,
} from './host'

const props = defineProps(nativeAccountFormProps)
const emit = defineEmits<{ (e: 'update:modelValue', value: Record<string, unknown>): void }>()

const { t } = useGrokBuildHost()

const type = computed(() => props.accountType?.type ?? '')
const editing = computed(() => props.mode === 'edit')

/** The credentials as they were when the form opened. */
const original = ref<Record<string, unknown>>({})
/** The account authorized or bound in this form, not saved yet. */
const fresh = ref<AuthorizedAccount | null>(null)
const reauthOpen = ref(false)
const method = ref<'hub' | 'key'>('hub')
const needAuth = ref(false)

const legacy = computed(() => editing.value && isLegacyAccount(original.value) && !fresh.value)
const bound = computed(() => fresh.value !== null || (editing.value && hasAccountKey(original.value)))
const showFlow = computed(() => !bound.value || reauthOpen.value)

// ---- what the hub has of the account

const remote = ref<RemoteAccount | null>(null)
const remoteState = ref<'none' | 'loading' | 'loaded' | 'failed'>('none')
const remoteFailure = ref<unknown>(null)
const baseline = ref<AccountParams>(paramsOf(null))
const params = reactive<AccountParams>(paramsOf(null))
const paramsLocked = computed(() => !fresh.value && (remoteState.value === 'loading' || remoteState.value === 'failed'))
const changed = computed(() => (paramsLocked.value ? {} : changedParams(params, baseline.value)))
let session = 0

function setBaseline(source: object | null) {
  baseline.value = paramsOf(source)
  Object.assign(params, baseline.value)
}

async function loadRemote(id: number) {
  const mine = session
  remoteState.value = 'loading'
  remoteFailure.value = null
  try {
    const res = await fetchRemoteAccount(id)
    if (mine !== session) return
    if (res.reachable && res.account) {
      remote.value = res.account
      setBaseline(res.account)
      remoteState.value = 'loaded'
      return
    }
    remoteFailure.value = res.warning
  } catch (e) {
    if (mine !== session) return
    remoteFailure.value = e
  }
  remoteState.value = 'failed'
}

function open() {
  session++
  original.value = { ...props.modelValue }
  fresh.value = null
  reauthOpen.value = false
  method.value = 'hub'
  needAuth.value = false
  importFailure.value = null
  remote.value = null
  remoteState.value = 'none'
  remoteFailure.value = null
  setBaseline(original.value)
  if (editing.value && props.account?.id && hasAccountKey(original.value)) void loadRemote(props.account.id)
}

// ---- moving an older account to the hub

const importing = ref(false)
const importFailure = ref<unknown>(null)

async function onImport() {
  const id = props.account?.id
  if (!id) return
  const mine = session
  importing.value = true
  importFailure.value = null
  try {
    const credentials = await importLegacyAccount(id)
    if (mine === session) onAuthorized({ credentials })
  } catch (e) {
    if (mine === session) importFailure.value = e
  } finally {
    importing.value = false
  }
}

// ---- the v-model

const publish = () => emit('update:modelValue', submittedModel(original.value, fresh.value?.credentials ?? null, changed.value))

function onParam(field: ParamField, value: string) {
  params[field] = value
  publish()
}

/** Compares the parameters with those of another account, keeping the edits. */
function rebase(source: object) {
  const edits = changed.value
  setBaseline(source)
  Object.assign(params, edits)
}

function onAuthorized(account: AuthorizedAccount) {
  // An answer without the parameters says nothing about them.
  if (account.account?.agent_id) rebase(account.account)
  fresh.value = account
  reauthOpen.value = false
  needAuth.value = false
  publish()
}

function cancelReauth() {
  const undo = fresh.value !== null
  fresh.value = null
  reauthOpen.value = false
  if (!undo) return
  rebase(remote.value ?? original.value)
  publish()
}

watch(() => [props.account?.id, type.value, props.mode] as const, open, { immediate: true })
watch(
  () => props.modelValue,
  (v) => {
    // The editor emptied the form for the next account.
    const filled = fresh.value !== null || Object.keys(changed.value).length > 0
    if (!editing.value && filled && Object.keys(v ?? {}).length === 0) open()
  }
)

const authPayload = computed<AuthPayload>(() => ({
  ...changed.value,
  ...(editing.value && props.account?.id ? { account_id: props.account.id } : {}),
  // Authorizing once more before saving is about the same account of the hub.
  ...fresh.value?.credentials,
}))

const shown = computed(() => {
  const from = (key: string) => strOf(fresh.value?.account, key) || (fresh.value ? '' : strOf(remote.value, key) || strOf(original.value, key))
  const id = fresh.value ? fresh.value.credentials.remote_account_id : original.value.remote_account_id
  return { id: id ? String(id) : '', email: from('email'), userId: from('user_id'), teamId: from('team_id'), plan: from('plan') }
})

const serverErrors = computed(() => unclaimedServerErrors(props.errors))
const methods = computed(() => [
  { value: 'hub', label: t('auth.methodHub') },
  { value: 'key', label: t('auth.methodKey') },
])

function validate(): boolean {
  needAuth.value = !bound.value && !legacy.value
  return !needAuth.value && PARAM_FIELDS.every((k) => !paramProblem(k, params[k]))
}

defineExpose({ validate })
</script>

<template>
  <div class="grok-build-stack" data-testid="grok-build-auth-form" :data-type="type" :data-mode="mode">
    <SAlert v-if="needAuth" tone="danger" dense data-testid="grok-build-validate-error">{{ t('auth.needAuth') }}</SAlert>

    <SAlert v-if="serverErrors.length" tone="danger" dense :title="t('auth.serverErrors')" data-testid="grok-build-server-errors">
      <ul class="grok-build-list">
        <li v-for="[field, message] in serverErrors" :key="field">{{ localizeMessage(message) }}</li>
      </ul>
    </SAlert>

    <SAlert v-if="legacy" tone="warning" :title="t('auth.legacyTitle')" data-testid="grok-build-legacy">
      {{ t('auth.legacyHint') }}
      <div v-if="importFailure" class="grok-build-break" data-testid="grok-build-import-error">
        {{ errorMessage(importFailure, t('actionFailed')) }}
      </div>
      <template #actions>
        <SButton type="button" size="sm" variant="primary" :loading="importing" data-testid="grok-build-import" @click="onImport">
          {{ t('auth.importAction') }}
        </SButton>
      </template>
    </SAlert>

    <div v-if="bound" class="grok-build-panel" data-testid="grok-build-authorized">
      <div class="grok-build-row">
        <SBadge tone="success">{{ t(fresh ? 'auth.authorizedUnsaved' : 'auth.authorized') }}</SBadge>
        <SButton v-if="!reauthOpen" type="button" size="sm" variant="secondary" data-testid="grok-build-reauthorize" @click="reauthOpen = true">
          {{ t('auth.reauthorize') }}
        </SButton>
        <SButton
          v-if="reauthOpen || (fresh && editing)"
          type="button"
          size="sm"
          variant="ghost"
          data-testid="grok-build-cancel-reauth"
          @click="reauthOpen && fresh ? (reauthOpen = false) : cancelReauth()"
        >
          {{ t('auth.cancel') }}
        </SButton>
      </div>
      <SDescriptions dense>
        <SDescItem v-if="shown.id" :label="t('auth.remoteId')" mono>{{ shown.id }}</SDescItem>
        <SDescItem v-if="shown.email" :label="t('auth.email')">{{ shown.email }}</SDescItem>
        <SDescItem v-if="shown.plan" :label="t('billing.plan')">{{ shown.plan }}</SDescItem>
        <SDescItem v-if="shown.userId" :label="t('auth.userId')" mono>{{ shown.userId }}</SDescItem>
        <SDescItem v-if="shown.teamId" :label="t('auth.teamId')" mono>{{ shown.teamId }}</SDescItem>
      </SDescriptions>
    </div>

    <div v-if="showFlow" class="grok-build-panel" data-testid="grok-build-flow">
      <div>
        <SSegmented v-model="method" size="sm" :options="methods" :aria-label="t('auth.method')" data-testid="grok-build-method" />
      </div>
      <GrokKeyFlow v-if="method === 'key'" @authorized="onAuthorized" />
      <GrokOAuthFlow v-else-if="type === 'grok_oauth'" :proxy-ticket="proxyTicket" :auth="authPayload" @authorized="onAuthorized" />
      <GrokDeviceFlow v-else-if="type === 'grok_device'" :proxy-ticket="proxyTicket" :auth="authPayload" @authorized="onAuthorized" />
      <GrokSsoFlow v-else-if="type === 'grok_sso'" :proxy-ticket="proxyTicket" :auth="authPayload" @authorized="onAuthorized" />
    </div>

    <SAlert v-if="remoteState === 'failed' && !fresh" tone="warning" dense :title="t('auth.remoteFailed')" data-testid="grok-build-remote-warning">
      <span class="grok-build-break">{{ errorMessage(remoteFailure, t('settings.remoteUnknown')) }}</span>
    </SAlert>
    <GrokAccountParams :params="params" :errors="errors" :disabled="paramsLocked" @change="onParam" />
  </div>
</template>
