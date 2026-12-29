<script setup lang="ts">
// Native account form of the antigravity plugin (manifest accountTypes[].form
// {mode: "native", component: "AntigravityAuthForm"}).
// Supports 3 tabs:
//   1. Google OAuth browser flow (`/auth/google/start` -> `/auth/google/exchange`)
//   2. Refresh Token / OAuth JSON import (`/auth/token/import`)
//   3. Direct `agh_ak_...` account key binding (`/auth/key/verify`)
// Forwards the outer AccountProxyField's `proxyTicket` via `X-Sub2API-Proxy-Ticket`.
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import {
  nativeAccountFormProps,
  SAlert,
  SButton,
  SChip,
  SCopyButton,
  SCredentialForm,
  SDescItem,
  SDescriptions,
  SField,
  SHint,
  SIcon,
  SInput,
  SLink,
  SSegmented,
  SSteps,
  STextarea,
  useCredentialForm,
  type SelectOption
} from '@sub2api/ui'
import { safeIssueUrl } from './accountIssue'
import { classifyPlan, googleCallbackShape, syncCachesFromRemoteView } from './caches'
import {
  errorMessage,
  exchangeGoogleOAuth,
  fetchRemoteAccount,
  importRefreshToken,
  startGoogleOAuth,
  useAntigravityHost,
  verifyAccountKey,
  type AntigravityCredentials,
  type AuthCredentialsResponse,
  type GoogleOAuthStart,
  type HubAuthPayload,
  type RemoteAccountView
} from './host'
import { isValidSecretKey } from './settings'

const props = defineProps(nativeAccountFormProps)
const emit = defineEmits<{ (e: 'update:modelValue', value: Record<string, unknown>): void }>()
const host = useAntigravityHost()
const t = host.t

const form = useCredentialForm(props, emit, { rules: {} })

type AuthMethod = 'oauth' | 'import' | 'key'
type LocalErrorKey = '' | 'validate.inProgress' | 'validate.required'

const editing = computed(() => props.mode === 'edit')
const type = computed(() => props.accountType?.type ?? 'antigravity_oauth')

const accountKeyOf = (m: Record<string, unknown> | null | undefined): string =>
  typeof m?.account_api_key === 'string' ? m.account_api_key.trim() : ''
const hasAccountKey = (m: Record<string, unknown> | null | undefined): boolean => accountKeyOf(m) !== ''

let lastEmittedRef: Record<string, unknown> | null = null
const original = ref<Record<string, unknown>>({ ...(props.modelValue ?? {}) })
const draftModel = ref<Record<string, unknown>>({ ...(props.modelValue ?? {}) })
const fresh = ref<AntigravityCredentials | null>(null)
const freshRemote = ref<RemoteAccountView | null>(null)
const pendingCreatedTarget = ref<{ remoteAccountId?: number; accountApiKey?: string } | null>(null)
const reauthOpen = ref(false)
const localError = ref<LocalErrorKey>('')
const root = ref<HTMLElement>()

const remoteAccount = ref<RemoteAccountView | null>(null)
const remoteFailure = ref<unknown>(null)
const remoteWarning = computed(() =>
  remoteFailure.value === null ? '' : errorMessage(remoteFailure.value, t('settings.remoteUnknownReason'))
)
let remoteReqSeq = 0

async function loadRemoteAccount(id: number | undefined) {
  const seq = ++remoteReqSeq
  remoteAccount.value = null
  remoteFailure.value = null
  if (!editing.value || !id || typeof host.pluginApi?.post !== 'function') return
  try {
    const res = await fetchRemoteAccount(id)
    if (seq !== remoteReqSeq) return
    if (res?.reachable && res.account) {
      remoteAccount.value = res.account
      syncCachesFromRemoteView(id, res.account)
    } else {
      remoteFailure.value = res && !res.reachable && res.warning ? res.warning : null
    }
  } catch (e) {
    if (seq !== remoteReqSeq) return
    remoteFailure.value = e
  }
}

void loadRemoteAccount(props.account?.id)

const authMethod = ref<AuthMethod>('oauth')
const authMethodOptions = computed<SelectOption[]>(() => [
  { value: 'oauth', label: t('auth.modeOauth') },
  { value: 'import', label: t('auth.modeImport') },
  { value: 'key', label: t('auth.modeKey') }
])

// --- Tab 1: Google OAuth state
const oauthSession = ref<GoogleOAuthStart | null>(null)
const oauthCallback = ref('')
const oauthBusy = ref<'' | 'start' | 'exchange'>('')
const oauthFailure = ref<unknown>(null)
const oauthErrorText = computed(() => (oauthFailure.value ? errorMessage(oauthFailure.value, t('actionFailed')) : ''))
const callbackShape = computed(() => googleCallbackShape(oauthCallback.value))
const callbackShapeHint = computed(() =>
  callbackShape.value === 'invalid' || callbackShape.value === 'denied' || callbackShape.value === 'no_code'
    ? t(`oauth.shape.${callbackShape.value}`)
    : ''
)
const oauthSteps = computed(() => [
  { key: 'open', title: t('oauth.step1') },
  { key: 'paste', title: t('oauth.step2') }
])

// --- Tab 2: Refresh Token / JSON import state
const importRawInput = ref('')
const importEmail = ref('')
const importBusy = ref(false)
const importFailure = ref<unknown>(null)
const importErrorText = computed(() => (importFailure.value ? errorMessage(importFailure.value, t('actionFailed')) : ''))

// --- Tab 3: Direct key binding state
const directApiKey = ref('')
const keyInvalid = ref(false)
const keyBusy = ref(false)
const keyFailure = ref<unknown>(null)
const keyErrorText = computed(() => (keyFailure.value ? errorMessage(keyFailure.value, t('actionFailed')) : ''))

let flowGen = 0
onBeforeUnmount(() => {
  flowGen++
})

const flowBusy = computed(
  () => oauthBusy.value !== '' || oauthSession.value !== null || importBusy.value || keyBusy.value
)

function resetFlows() {
  flowGen++
  oauthSession.value = null
  oauthCallback.value = ''
  oauthBusy.value = ''
  oauthFailure.value = null
  importRawInput.value = ''
  importEmail.value = ''
  importBusy.value = false
  importFailure.value = null
  directApiKey.value = ''
  keyInvalid.value = false
  keyBusy.value = false
  keyFailure.value = null
}

watch(oauthCallback, () => {
  oauthFailure.value = null
})
watch(importRawInput, () => {
  importFailure.value = null
})
watch(directApiKey, () => {
  keyInvalid.value = false
  keyFailure.value = null
})

watch(
  () => [props.account?.id, type.value, props.mode] as const,
  () => {
    const next = { ...(props.modelValue ?? {}) }
    original.value = next
    draftModel.value = next
    fresh.value = null
    freshRemote.value = null
    pendingCreatedTarget.value = null
    reauthOpen.value = false
    localError.value = ''
    authMethod.value = 'oauth'
    resetFlows()
    form.clearValidate()
    void loadRemoteAccount(props.account?.id)
  }
)

watch(
  () => props.modelValue,
  (v) => {
    if (v === lastEmittedRef) {
      lastEmittedRef = null
      return
    }
    lastEmittedRef = null
    if (fresh.value && !hasAccountKey(v)) {
      fresh.value = null
      freshRemote.value = null
    }
    if (props.mode === 'create' && v && Object.keys(v).length === 0) {
      pendingCreatedTarget.value = null
      original.value = {}
      draftModel.value = {}
      resetFlows()
      return
    }
    draftModel.value = { ...(v ?? {}) }
  }
)

const hasCurrent = computed(() => editing.value && hasAccountKey(original.value))
const showFlow = computed(() => !fresh.value && (!hasCurrent.value || reauthOpen.value))

const currentView = computed(() => {
  const rem = remoteAccount.value
  const orig = original.value
  const email = rem?.email || (typeof orig.email === 'string' ? orig.email : '')
  const projectId = rem?.project_id || (typeof orig.project_id === 'string' ? orig.project_id : '')
  const remoteId =
    rem?.remote_account_id ??
    rem?.id ??
    (typeof orig.remote_account_id === 'number' && orig.remote_account_id > 0 ? orig.remote_account_id : undefined)
  const plan = classifyPlan(
    rem?.plan_type || (typeof orig.plan_type === 'string' ? orig.plan_type : ''),
    rem?.plan_label || (typeof orig.plan_label === 'string' ? orig.plan_label : '')
  )
  return { email, projectId, remoteId, plan }
})

const freshView = computed(() => {
  const c = fresh.value
  const r = freshRemote.value
  const email = r?.email || c?.email || ''
  const projectId = r?.project_id || c?.project_id || ''
  const remoteId = r?.remote_account_id ?? r?.id ?? c?.remote_account_id
  const plan = classifyPlan(r?.plan_type || c?.plan_type, r?.plan_label || c?.plan_label)
  const verifyUrl = safeIssueUrl(r?.verify_url)
  return { email, projectId, remoteId, plan, verifyUrl }
})

const hubAuthPayload = computed<HubAuthPayload>(() => {
  const existingKey = accountKeyOf(draftModel.value) || accountKeyOf(original.value)
  if (props.account?.id) {
    return {
      account_id: props.account.id,
      ...(existingKey ? { account_api_key: existingKey } : {})
    }
  }
  return {
    ...(pendingCreatedTarget.value?.remoteAccountId
      ? { remote_account_id: pendingCreatedTarget.value.remoteAccountId }
      : {}),
    ...(pendingCreatedTarget.value?.accountApiKey
      ? { account_api_key: pendingCreatedTarget.value.accountApiKey }
      : {})
  }
})

function emitModelUpdate(next: Record<string, unknown>) {
  draftModel.value = next
  lastEmittedRef = next
  emit('update:modelValue', next)
}

function applyAuthorized(res: AuthCredentialsResponse) {
  const creds = res.credentials
  fresh.value = creds
  freshRemote.value = res.account ?? null
  localError.value = ''
  if (props.account?.id && res.account) {
    syncCachesFromRemoteView(props.account.id, res.account)
  }
  if (!props.account?.id) {
    const rem =
      typeof creds.remote_account_id === 'number' && creds.remote_account_id > 0
        ? creds.remote_account_id
        : undefined
    const key = creds.account_api_key?.trim() || undefined
    if (rem || key) {
      pendingCreatedTarget.value = { remoteAccountId: rem, accountApiKey: key }
    }
  }
  const merged: Record<string, unknown> = {
    account_api_key: creds.account_api_key
  }
  if (typeof creds.remote_account_id === 'number' && creds.remote_account_id > 0) {
    merged.remote_account_id = creds.remote_account_id
  }
  if (creds.email) merged.email = creds.email
  if (creds.plan_type) merged.plan_type = creds.plan_type
  if (creds.plan_label) merged.plan_label = creds.plan_label
  if (creds.project_id) merged.project_id = creds.project_id
  if (creds.auth_type) merged.auth_type = creds.auth_type
  if (creds.subject_id) merged.subject_id = creds.subject_id
  if (creds.token_expires_at) merged.token_expires_at = creds.token_expires_at
  emitModelUpdate(merged)
}

async function onStartOAuth() {
  const gen = ++flowGen
  oauthFailure.value = null
  localError.value = ''
  oauthBusy.value = 'start'
  try {
    const ticket = props.proxyTicket ? await props.proxyTicket() : ''
    const started = await startGoogleOAuth(hubAuthPayload.value, ticket)
    if (gen !== flowGen) return
    oauthSession.value = started
    oauthCallback.value = ''
  } catch (e) {
    if (gen !== flowGen) return
    oauthFailure.value = e
  } finally {
    if (gen === flowGen) oauthBusy.value = ''
  }
}

async function onCompleteOAuth() {
  if (!oauthSession.value || !oauthCallback.value.trim() || oauthBusy.value) return
  const gen = ++flowGen
  oauthFailure.value = null
  localError.value = ''
  oauthBusy.value = 'exchange'
  try {
    const ticket = props.proxyTicket ? await props.proxyTicket() : ''
    const res = await exchangeGoogleOAuth(
      oauthSession.value.session_id,
      oauthCallback.value.trim(),
      hubAuthPayload.value,
      ticket
    )
    if (gen !== flowGen) return
    oauthSession.value = null
    oauthCallback.value = ''
    oauthBusy.value = ''
    applyAuthorized(res)
  } catch (e) {
    if (gen !== flowGen) return
    oauthFailure.value = e
    oauthBusy.value = ''
  }
}

async function onSubmitImport() {
  const raw = importRawInput.value.trim()
  if (!raw || importBusy.value) return
  const gen = ++flowGen
  importFailure.value = null
  localError.value = ''
  importBusy.value = true
  try {
    const ticket = props.proxyTicket ? await props.proxyTicket() : ''
    const email = importEmail.value.trim()
    const res = await importRefreshToken(
      {
        ...hubAuthPayload.value,
        raw_input: raw,
        ...(email ? { email } : {})
      },
      ticket
    )
    if (gen !== flowGen) return
    importRawInput.value = ''
    importEmail.value = ''
    importBusy.value = false
    applyAuthorized(res)
  } catch (e) {
    if (gen !== flowGen) return
    importFailure.value = e
    importBusy.value = false
  }
}

async function onVerifyKey() {
  const key = directApiKey.value.trim()
  keyInvalid.value = false
  keyFailure.value = null
  localError.value = ''
  if (!key || keyBusy.value) return
  if (!isValidSecretKey(key)) {
    keyInvalid.value = true
    return
  }
  const gen = ++flowGen
  keyBusy.value = true
  try {
    const res = await verifyAccountKey({
      account_api_key: key,
      ...(props.account?.id ? { account_id: props.account.id } : {})
    })
    if (gen !== flowGen) return
    directApiKey.value = ''
    keyBusy.value = false
    applyAuthorized(res)
  } catch (e) {
    if (gen !== flowGen) return
    keyFailure.value = e
    keyBusy.value = false
  }
}

function again() {
  fresh.value = null
  freshRemote.value = null
  localError.value = ''
  resetFlows()
  emitModelUpdate(editing.value ? { ...original.value } : {})
  reauthOpen.value = editing.value && hasCurrent.value
}

function openReauth() {
  reauthOpen.value = true
  localError.value = ''
}

function cancelReauth() {
  reauthOpen.value = false
  resetFlows()
}

async function validate(): Promise<boolean> {
  const candidate = hasAccountKey(props.modelValue) ? props.modelValue : draftModel.value
  if (hasAccountKey(candidate)) {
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

      <div v-if="hasCurrent && !fresh" class="antigravity-panel" data-testid="antigravity-current">
        <div class="antigravity-between">
          <span class="antigravity-title">{{ t('current.title') }}</span>
          <SChip v-if="currentView.plan.shortText" size="xs" :tone="currentView.plan.chipTone">
            {{ currentView.plan.shortText }}
          </SChip>
        </div>
        <SDescriptions dense label-width="8.5rem">
          <SDescItem :label="t('current.email')" :value="currentView.email || t('current.unknown')" />
          <SDescItem v-if="currentView.projectId" :label="t('current.projectId')" :value="currentView.projectId" mono />
          <SDescItem
            v-if="currentView.remoteId"
            :label="t('current.remoteAccountId')"
            :value="`#${currentView.remoteId}`"
            mono
          />
        </SDescriptions>
        <div class="antigravity-row">
          <SButton v-if="!reauthOpen" size="sm" icon="refresh" data-testid="antigravity-reauth" @click="openReauth">
            {{ t('current.reauth') }}
          </SButton>
          <SButton v-else size="sm" variant="ghost" data-testid="antigravity-reauth-cancel" @click="cancelReauth">
            {{ t('current.cancelReauth') }}
          </SButton>
        </div>
        <SHint size="xs">{{ reauthOpen ? t('current.reauthHint') : t('current.kept') }}</SHint>
      </div>

      <template v-if="fresh">
        <SAlert
          tone="success"
          :title="hasCurrent ? t('done.titleReauth') : t('done.title')"
          data-testid="antigravity-authorized"
        >
          <div class="antigravity-stack">
            <span v-if="freshView.email" class="antigravity-break" data-testid="antigravity-authorized-email">
              {{
                freshView.plan.shortText
                  ? t('done.detail', { email: freshView.email, plan: freshView.plan.shortText })
                  : freshView.email
              }}
            </span>
            <span v-else>{{ t('done.noEmail') }}</span>
            <span v-if="freshView.projectId" class="antigravity-sub antigravity-mono" data-testid="antigravity-authorized-project">
              {{ t('current.projectId') }}: {{ freshView.projectId }}
            </span>
            <span v-if="freshView.remoteId" class="antigravity-sub antigravity-num" data-testid="antigravity-authorized-remote-id">
              {{ t('current.remoteAccountId') }}: #{{ freshView.remoteId }}
            </span>
          </div>
          <template #actions>
            <SButton size="sm" variant="ghost" icon="refresh" data-testid="antigravity-again" @click="again">
              {{ t('done.again') }}
            </SButton>
          </template>
        </SAlert>

        <SAlert
          v-if="freshView.verifyUrl"
          tone="warning"
          dense
          :title="t('auth.verifyRequiredTitle')"
          data-testid="antigravity-auth-verify-notice"
        >
          <div class="antigravity-stack">
            <span>{{ t('auth.verifyRequiredHint') }}</span>
            <div class="antigravity-row">
              <SLink :href="freshView.verifyUrl" external class="antigravity-link" data-testid="antigravity-auth-verify-link">
                <SIcon name="external" class="antigravity-icon" />{{ t('issue.openVerifyUrl') }}
              </SLink>
              <SCopyButton :text="freshView.verifyUrl" :label="t('issue.copyUrl')" size="xs" variant="secondary" />
            </div>
          </div>
        </SAlert>
      </template>

      <template v-if="showFlow">
        <SAlert tone="info" dense icon="info" data-testid="antigravity-auth-notice">
          {{ t('auth.notice') }}
        </SAlert>

        <div class="antigravity-panel" data-testid="antigravity-auth-panel">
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

          <!-- Tab 1: Google OAuth -->
          <div v-if="authMethod === 'oauth'" class="antigravity-stack" data-testid="antigravity-oauth-flow">
            <SHint size="xs">{{ t('oauth.intro') }}</SHint>

            <div v-if="!oauthSession" class="antigravity-row">
              <SButton
                variant="primary"
                icon="link"
                :loading="oauthBusy === 'start'"
                data-testid="antigravity-oauth-start"
                @click="onStartOAuth"
              >
                {{ t('oauth.generate') }}
              </SButton>
            </div>

            <SSteps v-else :steps="oauthSteps" direction="vertical" :current="oauthCallback.trim() ? 'paste' : 'open'">
              <template #step-open>
                <div class="antigravity-step-body">
                  <div class="antigravity-row-nowrap">
                    <SInput
                      :model-value="oauthSession.authorize_url"
                      readonly
                      mono
                      size="sm"
                      class="antigravity-grow"
                      :aria-label="t('oauth.linkLabel')"
                      data-testid="antigravity-oauth-url"
                    />
                    <SCopyButton
                      :text="oauthSession.authorize_url"
                      :label="t('oauth.copyLink')"
                      icon-only
                      variant="secondary"
                      size="sm"
                    />
                  </div>
                  <div class="antigravity-row">
                    <SLink :href="oauthSession.authorize_url" external class="antigravity-link" data-testid="antigravity-oauth-open">
                      <SIcon name="external" class="antigravity-icon" />{{ t('oauth.openLink') }}
                    </SLink>
                    <SButton
                      size="xs"
                      variant="ghost"
                      icon="refresh"
                      :loading="oauthBusy === 'start'"
                      :disabled="oauthBusy === 'exchange'"
                      data-testid="antigravity-oauth-regenerate"
                      @click="onStartOAuth"
                    >
                      {{ t('oauth.regenerate') }}
                    </SButton>
                  </div>
                </div>
              </template>

              <template #step-paste>
                <div class="antigravity-step-body">
                  <SAlert tone="info" dense icon="info">{{ t('oauth.redirectNote') }}</SAlert>
                  <SField :label="t('oauth.callbackLabel')" size="sm">
                    <div class="antigravity-row">
                      <SInput
                        v-model="oauthCallback"
                        mono
                        class="antigravity-grow antigravity-min"
                        autocomplete="off"
                        :disabled="oauthBusy === 'exchange'"
                        :placeholder="t('oauth.callbackPlaceholder')"
                        data-testid="antigravity-oauth-callback"
                        @keydown.enter.prevent="onCompleteOAuth"
                      />
                      <SButton
                        variant="primary"
                        :loading="oauthBusy === 'exchange'"
                        :disabled="!oauthCallback.trim() || callbackShape === 'invalid'"
                        data-testid="antigravity-oauth-complete"
                        @click="onCompleteOAuth"
                      >
                        {{ t('oauth.complete') }}
                      </SButton>
                    </div>
                  </SField>
                  <SHint v-if="callbackShapeHint" tone="warning" size="xs" data-testid="antigravity-oauth-shape">
                    {{ callbackShapeHint }}
                  </SHint>
                </div>
              </template>
            </SSteps>

            <SAlert v-if="oauthErrorText" tone="danger" dense :title="t('oauth.failed')" data-testid="antigravity-oauth-error">
              <span class="antigravity-break">{{ oauthErrorText }}</span>
            </SAlert>
          </div>

          <!-- Tab 2: Refresh Token / JSON Import -->
          <div v-else-if="authMethod === 'import'" class="antigravity-stack" data-testid="antigravity-import-flow">
            <SHint size="xs">{{ t('auth.importIntro') }}</SHint>
            <SField :label="t('auth.importInputLabel')" :hint="t('auth.importInputHint')" size="sm">
              <STextarea
                v-model="importRawInput"
                mono
                :rows="4"
                :disabled="importBusy"
                :placeholder="t('auth.importPlaceholder')"
                data-testid="antigravity-import-input"
              />
            </SField>
            <SField :label="t('auth.importEmailLabel')" size="sm">
              <SInput
                v-model="importEmail"
                :disabled="importBusy"
                :placeholder="t('auth.importEmailPlaceholder')"
                data-testid="antigravity-import-email"
              />
            </SField>
            <div class="antigravity-row">
              <SButton
                variant="primary"
                icon="check"
                :loading="importBusy"
                :disabled="!importRawInput.trim()"
                data-testid="antigravity-import-submit"
                @click="onSubmitImport"
              >
                {{ t('auth.importSubmit') }}
              </SButton>
            </div>
            <SAlert v-if="importErrorText" tone="danger" dense :title="t('auth.importFailed')" data-testid="antigravity-import-error">
              <span class="antigravity-break">{{ importErrorText }}</span>
            </SAlert>
          </div>

          <!-- Tab 3: Direct agh_ak_... Key Binding -->
          <div v-else class="antigravity-stack" data-testid="antigravity-key-flow">
            <SHint size="xs">{{ t('auth.keyIntro') }}</SHint>
            <SField
              :label="t('auth.accountApiKey')"
              :hint="t('auth.accountApiKeyHint')"
              :error="keyInvalid ? t('settings.hubApiKeyInvalid') : undefined"
              size="sm"
            >
              <div class="antigravity-row">
                <SInput
                  v-model="directApiKey"
                  type="password"
                  revealable
                  mono
                  class="antigravity-grow antigravity-min"
                  autocomplete="new-password"
                  spellcheck="false"
                  :disabled="keyBusy"
                  placeholder="agh_ak_..."
                  data-testid="antigravity-key-input"
                  @keydown.enter.prevent="onVerifyKey"
                />
                <SButton
                  variant="primary"
                  icon="check"
                  :loading="keyBusy"
                  :disabled="!directApiKey.trim()"
                  data-testid="antigravity-key-verify"
                  @click="onVerifyKey"
                >
                  {{ t('auth.verifyKey') }}
                </SButton>
              </div>
            </SField>
            <SAlert v-if="keyErrorText" tone="danger" dense :title="t('auth.verifyFailed')" data-testid="antigravity-key-error">
              <span class="antigravity-break">{{ keyErrorText }}</span>
            </SAlert>
          </div>
        </div>
      </template>

      <SAlert v-if="localError" tone="danger" dense data-testid="antigravity-validate-error">
        {{ t(localError) }}
      </SAlert>
    </SCredentialForm>
  </div>
</template>
