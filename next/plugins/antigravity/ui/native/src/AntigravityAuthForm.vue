<script setup lang="ts">
// Native account form of the antigravity plugin (manifest accountTypes[].form
// {mode: "native", component: "AntigravityAuthForm"}): Google OAuth, import of a refresh token, or an agh_ak_... key
// the hub already has. Each is a panel in auth/; this file keeps the credentials to save.
import { computed, nextTick, reactive, ref, shallowRef, watch, type Component } from 'vue'
import { nativeAccountFormProps, SAlert, SCredentialForm, SSegmented, useCredentialForm, type SelectOption } from '@sub2api/ui'
import AntigravityAuthResult from './auth/AntigravityAuthResult.vue'
import AntigravityBoundAccount from './auth/AntigravityBoundAccount.vue'
import AntigravityImportPanel from './auth/AntigravityImportPanel.vue'
import AntigravityKeyPanel from './auth/AntigravityKeyPanel.vue'
import AntigravityOAuthPanel from './auth/AntigravityOAuthPanel.vue'
import { accountKeyOf, accountViewOf, credentialsModel, remoteIdOf, sameRemoteAccount, type CredentialsModel } from './auth/authModel'
import { requestAccountIssue, syncCachesFromRemoteView } from './caches'
import {
  errorMessage,
  fetchRemoteAccount,
  useAntigravityHost,
  type AuthCredentialsResponse,
  type HubAuthPayload,
  type RemoteAccountView
} from './host'

const props = defineProps(nativeAccountFormProps)
const emit = defineEmits<{ (e: 'update:modelValue', value: Record<string, unknown>): void }>()
const host = useAntigravityHost()
const t = host.t

const form = useCredentialForm(props, emit, { rules: {} })

type AuthMethod = 'oauth' | 'import' | 'key'
const PANELS: Record<AuthMethod, Component> = {
  oauth: AntigravityOAuthPanel,
  import: AntigravityImportPanel,
  key: AntigravityKeyPanel
}

const editing = computed(() => props.mode === 'edit')
const type = computed(() => props.accountType?.type ?? 'antigravity_oauth')

// original is what is saved, draft what the form would save.
const original = ref<CredentialsModel>({ ...(props.modelValue ?? {}) })
const draft = ref<CredentialsModel>({ ...(props.modelValue ?? {}) })
let lastEmitted: CredentialsModel | null = null

const fresh = shallowRef<AuthCredentialsResponse | null>(null)
// The hub account made for a new account: authorizing again updates it instead of making another.
const created = shallowRef<HubAuthPayload>({})
const reauthOpen = ref(false)
const localError = ref<'' | 'validate.inProgress' | 'validate.required'>('')
const root = ref<HTMLElement>()

const remoteAccount = shallowRef<RemoteAccountView | null>(null)
const remoteFailure = shallowRef<unknown>(null)
const remoteWarning = computed(() =>
  remoteFailure.value === null ? '' : errorMessage(remoteFailure.value, t('settings.remoteUnknownReason'))
)
let remoteLoads = 0

async function loadRemoteAccount(id: number | undefined) {
  const seq = ++remoteLoads
  remoteAccount.value = null
  remoteFailure.value = null
  if (!editing.value || !id || typeof host.pluginApi?.post !== 'function') return
  try {
    const res = await fetchRemoteAccount(id)
    if (seq !== remoteLoads) return
    if (res?.reachable && res.account) {
      remoteAccount.value = res.account
      syncCachesFromRemoteView(id, res.account)
    } else {
      remoteFailure.value = (!res?.reachable && res?.warning) || null
    }
  } catch (e) {
    if (seq === remoteLoads) remoteFailure.value = e
  }
}

void loadRemoteAccount(props.account?.id)

const authMethod = ref<AuthMethod>('oauth')
const authMethodOptions = computed<SelectOption[]>(() => [
  { value: 'oauth', label: t('auth.modeOauth') },
  { value: 'import', label: t('auth.modeImport') },
  { value: 'key', label: t('auth.modeKey') }
])

const busy = reactive<Record<AuthMethod, boolean>>({ oauth: false, import: false, key: false })
const flowBusy = computed(() => busy.oauth || busy.import || busy.key)
// Bound to a method, not to the one shown: a panel in the background answers too.
const panelEvents = (method: AuthMethod) => ({
  authorized: (res: AuthCredentialsResponse) => onAuthorized(method, res),
  busy: (v: boolean) => (busy[method] = v)
})
const PANEL_EVENTS = { oauth: panelEvents('oauth'), import: panelEvents('import'), key: panelEvents('key') }
// A new key drops the panels with what was typed in them and the answers they wait for.
const panelsKey = ref(0)

function resetPanels() {
  panelsKey.value++
  Object.assign(busy, { oauth: false, import: false, key: false })
}

watch(
  () => [props.account?.id, type.value, props.mode] as const,
  () => {
    original.value = { ...(props.modelValue ?? {}) }
    draft.value = { ...original.value }
    fresh.value = null
    created.value = {}
    reauthOpen.value = false
    localError.value = ''
    authMethod.value = 'oauth'
    resetPanels()
    form.clearValidate()
    void loadRemoteAccount(props.account?.id)
  }
)

watch(
  () => props.modelValue,
  (v) => {
    const own = v === lastEmitted
    lastEmitted = null
    if (own) return
    if (!accountKeyOf(v)) fresh.value = null
    if (props.mode === 'create' && v && Object.keys(v).length === 0) {
      created.value = {}
      original.value = {}
      resetPanels()
    }
    draft.value = { ...(v ?? {}) }
  }
)

const hasCurrent = computed(() => editing.value && accountKeyOf(original.value) !== '')
const showFlow = computed(() => !fresh.value && (!hasCurrent.value || reauthOpen.value))

const currentView = computed(() => accountViewOf(remoteAccount.value, original.value))
const freshView = computed(() => accountViewOf(fresh.value?.account ?? null, { ...fresh.value?.credentials }))

const hubAuthPayload = computed<HubAuthPayload>(() => {
  if (!props.account?.id) return created.value
  const key = accountKeyOf(draft.value) || accountKeyOf(original.value)
  return { account_id: props.account.id, ...(key ? { account_api_key: key } : {}) }
})

function emitModelUpdate(next: CredentialsModel) {
  draft.value = next
  lastEmitted = next
  emit('update:modelValue', next)
}

function onAuthorized(method: AuthMethod, res: AuthCredentialsResponse) {
  fresh.value = res
  localError.value = ''
  resetPanels()
  const id = props.account?.id
  const next = credentialsModel(res.credentials)
  if (!id) {
    const remoteId = remoteIdOf(next)
    created.value = {
      ...(remoteId ? { remote_account_id: remoteId } : {}),
      ...(res.credentials.account_api_key ? { account_api_key: res.credentials.account_api_key } : {})
    }
  } else if (method !== 'key' && res.account && sameRemoteAccount(original.value, remoteAccount.value?.remote_account_id, res)) {
    // The saved account itself was authorized again, which the plugin has applied. Any other result is not the
    // account's before it is saved, so the list must not show it.
    remoteAccount.value = res.account
    syncCachesFromRemoteView(id, res.account)
    requestAccountIssue(id)
  }
  emitModelUpdate(next)
}

function again() {
  fresh.value = null
  localError.value = ''
  resetPanels()
  emitModelUpdate(editing.value ? { ...original.value } : {})
  reauthOpen.value = hasCurrent.value
}

function setReauthOpen(open: boolean) {
  reauthOpen.value = open
  if (open) localError.value = ''
  else resetPanels()
}

async function validate(): Promise<boolean> {
  if (accountKeyOf(props.modelValue) || accountKeyOf(draft.value)) {
    localError.value = ''
    return await form.validate()
  }
  localError.value = flowBusy.value ? 'validate.inProgress' : 'validate.required'
  await nextTick()
  root.value?.scrollIntoView?.({ block: 'nearest', behavior: 'smooth' })
  return false
}

defineExpose({ validate })
</script>

<template>
  <div ref="root" data-testid="antigravity-auth-form" :data-type="type" :data-mode="mode">
    <SCredentialForm :form="form">
      <SAlert
        v-if="remoteWarning"
        tone="warning"
        dense
        :title="t('current.remoteWarningTitle')"
        data-testid="antigravity-remote-warning"
      >
        <span class="antigravity-break">{{ remoteWarning }}</span>
      </SAlert>

      <AntigravityBoundAccount
        v-if="hasCurrent && !fresh"
        :view="currentView"
        :reauth-open="reauthOpen"
        @update:reauth-open="setReauthOpen"
      />
      <AntigravityAuthResult v-if="fresh" :view="freshView" :replaced="hasCurrent" @again="again" />

      <template v-if="showFlow">
        <SAlert tone="info" dense icon="info" data-testid="antigravity-auth-notice">
          {{ t('auth.notice') }}
        </SAlert>

        <div :key="panelsKey" class="antigravity-panel" data-testid="antigravity-auth-panel">
          <div class="antigravity-between">
            <span class="antigravity-title">{{ t('auth.modeTitle') }}</span>
            <SSegmented
              v-model="authMethod"
              :options="authMethodOptions"
              :aria-label="t('auth.modeTitle')"
              size="sm"
              data-testid="antigravity-auth-method"
            />
          </div>

          <!-- Kept alive: a look at another method must not lose a link waiting for its callback. -->
          <KeepAlive>
            <component
              :is="PANELS[authMethod]"
              :payload="hubAuthPayload"
              :proxy-ticket="proxyTicket"
              v-on="PANEL_EVENTS[authMethod]"
            />
          </KeepAlive>
        </div>
      </template>

      <SAlert v-if="localError" tone="danger" dense data-testid="antigravity-validate-error">
        {{ t(localError) }}
      </SAlert>
    </SCredentialForm>
  </div>
</template>
