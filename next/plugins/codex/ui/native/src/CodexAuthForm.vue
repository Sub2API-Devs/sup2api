<script setup lang="ts">
// Native account form of the codex plugin (manifest accountTypes[].form
// {mode: "native", component: "CodexAuthForm"}).
// - Forwards the outer AccountProxyField's `proxyTicket` via `X-Sub2API-Proxy-Ticket`
//   on OAuth and device-code calls.
// - Supports OAuth / device-code authorization (default) plus direct `cxh_ak_...`
//   key binding, reusing `pendingCreatedTarget` on `again()` in create mode so
//   Codex Hub updates the created account in-place without leaving orphans.
// - Always displays and binds Upstream Identity (`user_agent`, `originator`,
//   `pin_user_agent_version`, `installation_id`) and Quota & Credits Automation
//   directly on `v-model` without requiring re-authorization.
import { computed, nextTick, ref, watch } from 'vue'
import {
  nativeAccountFormProps,
  SAlert,
  SBadge,
  SButton,
  SCredentialForm,
  SDescItem,
  SDescriptions,
  SHint,
  SSegmented,
  useCredentialForm,
  type Rule,
  type SelectOption
} from '@sub2api/ui'
import {
  errorMessage,
  fetchRemoteAccount,
  useCodexHost,
  type CodexCredentials,
  type RemoteAccountView
} from './host'
import {
  accountKeyOf,
  AGENT_FIELDS,
  agentOf,
  AUTOMATION_FIELDS,
  buildHubAuthPayload,
  CLIENT_FIELDS,
  CODEX_FIELDS,
  FLOW_OF,
  generateUUIDv4,
  hasAccountKey,
  mergeCredentials,
  mergeLiveSubscription,
  mergeRemoteAccountSummary,
  normalizeLegacyCredentials,
  revertAuthorizedCredentials,
  summarize
} from './flow'
import { HEADER_VALUE, UUID_V4 } from './settings'
import CodexAgentFields from './CodexAgentFields.vue'
import CodexAutomationFields from './CodexAutomationFields.vue'
import CodexKeyVerifyPanel from './CodexKeyVerifyPanel.vue'
import CodexSubscriptionExpiry from './CodexSubscriptionExpiry.vue'
import DeviceFlow from './DeviceFlow.vue'
import OAuthFlow from './OAuthFlow.vue'
import UsageNotice from './UsageNotice.vue'
import { planLabel as planOf, setSubscription, subscriptionOf } from './subscription'

const props = defineProps(nativeAccountFormProps)
const emit = defineEmits<{ (e: 'update:modelValue', value: Record<string, unknown>): void }>()
const host = useCodexHost()
const t = host.t

const agentRule: Rule = { pattern: HEADER_VALUE, message: () => t('agent.invalid') }
const installationRule: Rule = {
  validator: (v) => {
    const s = typeof v === 'string' ? v : ''
    if (!s.trim()) return true
    if (!HEADER_VALUE.test(s)) return t('agent.invalid')
    return UUID_V4.test(s.trim()) || t('agent.invalidUuid')
  }
}
const autoResetDaysRule: Rule = {
  validator: (v) => {
    if (v === undefined || v === null || v === '' || (typeof v === 'string' && !v.trim())) return true
    const n = typeof v === 'number' ? v : Number(v)
    return (Number.isFinite(n) && n >= 0 && n <= 7) || t('automation.invalidDays')
  }
}

const form = useCredentialForm(props, emit, {
  rules: {
    ...Object.fromEntries(AGENT_FIELDS.map((k) => [k, agentRule])),
    installation_id: installationRule,
    auto_reset_days: autoResetDaysRule
  }
})

const type = computed(() => props.accountType!.type)
const flow = computed(() => FLOW_OF[type.value])
const editing = computed(() => props.mode === 'edit')

let lastEmittedRef: Record<string, unknown> | null = null

function initModelWithInstallationId(raw: Record<string, unknown> | null | undefined): Record<string, unknown> {
  const hadLegacyAlias =
    Boolean(raw) &&
    !(typeof raw?.account_api_key === 'string' && raw.account_api_key.trim() !== '') &&
    typeof raw?.hub_api_key === 'string' &&
    raw.hub_api_key.trim() !== ''
  const base = normalizeLegacyCredentials(raw)
  if (props.mode !== 'create') {
    if (hadLegacyAlias) {
      lastEmittedRef = base
      emit('update:modelValue', base)
    }
    return base
  }
  const cur = typeof base.installation_id === 'string' ? base.installation_id.trim() : ''
  if (!('installation_id' in base) || !cur) {
    const next = { ...base, installation_id: generateUUIDv4() }
    lastEmittedRef = next
    emit('update:modelValue', next)
    return next
  }
  return base
}

const initialModel = initModelWithInstallationId(props.modelValue)
const original = ref<Record<string, unknown>>(initialModel)
const draftModel = ref<Record<string, unknown>>(initialModel)
const fresh = ref<CodexCredentials | null>(null)
const pendingCreatedTarget = ref<{ remoteAccountId?: number; accountApiKey?: string } | null>(null)
const reauthOpen = ref(false)
const flowBusy = ref(false)
// Which message to show, translated in the template so it follows a language switch.
type LocalErrorKey = '' | 'validate.inProgress' | 'validate.required' | 'agent.invalid' | 'agent.invalidUuid'
const localError = ref<LocalErrorKey>('')
const localAgentError = ref<LocalErrorKey>('')
const localInstallationError = ref<LocalErrorKey>('')
const root = ref<HTMLElement>()
const keyPanel = ref<InstanceType<typeof CodexKeyVerifyPanel>>()

const remoteAccount = ref<RemoteAccountView | null>(null)
/** The raw failure, null while there is none: localized below, so it follows a language switch. */
const remoteFailure = ref<unknown>(null)
const remoteWarning = computed(() =>
  remoteFailure.value === null ? '' : errorMessage(remoteFailure.value, t('settings.remoteUnknownReason'))
)
const identityTouched = ref(false)
const automationTouched = ref(false)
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
      remoteFailure.value = null
      if (res.account.plan_type || res.account.subscription_active_until || res.account.expires_at) {
        setSubscription(id, {
          plan: res.account.plan_type,
          active_until: res.account.subscription_active_until ?? '',
          ...(typeof res.account.subscription_verified_at === 'number' && res.account.subscription_verified_at > 0
            ? { verified_at: res.account.subscription_verified_at }
            : {}),
          ...(typeof res.account.expires_at === 'number' && res.account.expires_at > 0
            ? { expires_at: res.account.expires_at }
            : {})
        })
      }
    } else {
      remoteAccount.value = null
      remoteFailure.value = res && !res.reachable && res.warning ? res.warning : null
    }
  } catch (e) {
    if (seq !== remoteReqSeq) return
    remoteAccount.value = null
    remoteFailure.value = e
  }
}

void loadRemoteAccount(props.account?.id)

const authMethod = ref<'hub' | 'key'>('hub')
const authMethodOptions = computed<SelectOption[]>(() => [
  { value: 'hub', label: t('auth.modeHub') },
  { value: 'key', label: t('auth.modeKey') }
])

watch(
  () => [props.account?.id, type.value, props.mode] as const,
  () => {
    const next = initModelWithInstallationId(props.modelValue)
    original.value = next
    draftModel.value = next
    fresh.value = null
    pendingCreatedTarget.value = null
    reauthOpen.value = false
    flowBusy.value = false
    localError.value = ''
    localAgentError.value = ''
    localInstallationError.value = ''
    identityTouched.value = false
    automationTouched.value = false
    authMethod.value = 'hub'
    keyPanel.value?.reset()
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
    }
    if (props.mode === 'create' && v && !('installation_id' in v) && Object.keys(v).length === 0) {
      pendingCreatedTarget.value = null
      identityTouched.value = false
      automationTouched.value = false
      const next = initModelWithInstallationId(v)
      original.value = next
      draftModel.value = next
      return
    }
    draftModel.value = normalizeLegacyCredentials(v)
  }
)

const current = computed(() =>
  mergeLiveSubscription(
    mergeRemoteAccountSummary(summarize(original.value), remoteAccount.value),
    props.account?.id ? subscriptionOf(props.account.id) : undefined
  )
)

const displayModel = computed<Record<string, unknown>>(() => {
  const out: Record<string, unknown> = { ...draftModel.value }
  const rem = remoteAccount.value
  if (!editing.value || !rem) return out
  if (!identityTouched.value) {
    out.user_agent = rem.user_agent ?? ''
    out.originator = rem.originator ?? ''
    out.pin_user_agent_version = Boolean(rem.pin_user_agent_version)
    if (rem.installation_id) out.installation_id = rem.installation_id
    else delete out.installation_id
  }
  if (!automationTouched.value) {
    out.auto_reset_mode = rem.auto_reset_mode ?? 'inherit'
    if (rem.auto_reset_threshold_dir === 'gte' || rem.auto_reset_threshold_dir === 'lte') {
      out.auto_reset_threshold_dir = rem.auto_reset_threshold_dir
    } else {
      delete out.auto_reset_threshold_dir
    }
    if (typeof rem.auto_reset_days === 'number' && Number.isFinite(rem.auto_reset_days)) {
      out.auto_reset_days = rem.auto_reset_days
    } else {
      delete out.auto_reset_days
    }
    out.auto_credits_mode = rem.auto_credits_mode ?? 'inherit'
  }
  return out
})
const hasCurrent = computed(() => editing.value && hasAccountKey(original.value))
const showFlow = computed(() => !fresh.value && (!hasCurrent.value || reauthOpen.value))
const freshSummary = computed(() => summarize(fresh.value as unknown as Record<string, unknown> | null))
const planLabel = (plan: string) => planOf(t, plan)

const currentSubscription = computed(() => ({
  plan: current.value.plan,
  active_until: current.value.activeUntil,
  ...(current.value.verifiedAt !== null ? { verified_at: current.value.verifiedAt } : {})
}))

function formatTime(ms: number | null): string {
  return ms ? host.i18n.formatDateTime(ms) : t('current.unknown')
}

const agent = computed(() => agentOf(displayModel.value))
const pinVersion = computed(() => displayModel.value.pin_user_agent_version === true)
const installationIdValue = computed(() =>
  typeof displayModel.value.installation_id === 'string' ? displayModel.value.installation_id : ''
)
const isGlobalAgent = computed(
  () => agent.value.user_agent.trim() === '' && agent.value.originator.trim() === ''
)

const existingAccountKey = computed(() => accountKeyOf(draftModel.value) || accountKeyOf(original.value))

const hubAuthPayload = computed(() =>
  buildHubAuthPayload({
    userAgent: isGlobalAgent.value ? '' : agent.value.user_agent,
    originator: isGlobalAgent.value ? '' : agent.value.originator,
    pinUserAgentVersion: isGlobalAgent.value ? undefined : pinVersion.value,
    installationId: installationIdValue.value,
    clearClientIdentity: isGlobalAgent.value,
    accountId: props.account?.id,
    remoteAccountId: props.account?.id ? undefined : pendingCreatedTarget.value?.remoteAccountId,
    accountApiKey: props.account?.id ? existingAccountKey.value : pendingCreatedTarget.value?.accountApiKey
  })
)

function validateClientDraft(model: Record<string, unknown>): boolean {
  localAgentError.value = ''
  localInstallationError.value = ''
  for (const k of AGENT_FIELDS) {
    const val = typeof model[k] === 'string' ? (model[k] as string) : ''
    if (val && !HEADER_VALUE.test(val)) {
      localAgentError.value = 'agent.invalid'
      return false
    }
  }
  const inst = typeof model.installation_id === 'string' ? model.installation_id : ''
  if (inst.trim()) {
    if (!HEADER_VALUE.test(inst)) {
      localInstallationError.value = 'agent.invalid'
      return false
    }
    if (!UUID_V4.test(inst.trim())) {
      localInstallationError.value = 'agent.invalidUuid'
      return false
    }
  }
  return true
}

function validateBeforeFlow(): boolean {
  return validateClientDraft(displayModel.value)
}

function onClearLocalError(field: 'agent' | 'installation_id') {
  if (field === 'agent') localAgentError.value = ''
  else localInstallationError.value = ''
}

function emitModelUpdate(next: Record<string, unknown>) {
  draftModel.value = next
  lastEmittedRef = next
  emit('update:modelValue', next)
}

function pruneUntouchedRemoteFields(src: Record<string, unknown>): { next: Record<string, unknown>; changed: boolean } {
  if (!editing.value || !remoteAccount.value || fresh.value) {
    return { next: src, changed: false }
  }
  const next: Record<string, unknown> = { ...src }
  let changed = false
  for (const k of CODEX_FIELDS) {
    if (k !== 'account_api_key' && k !== 'remote_account_id' && k in next) {
      delete next[k]
      changed = true
    }
  }
  if (!('remote_account_id' in next) && typeof remoteAccount.value.remote_account_id === 'number' && remoteAccount.value.remote_account_id > 0) {
    next.remote_account_id = remoteAccount.value.remote_account_id
    changed = true
  }
  if (!identityTouched.value) {
    for (const k of CLIENT_FIELDS) {
      if (k in next) {
        delete next[k]
        changed = true
      }
    }
  }
  if (!automationTouched.value) {
    for (const k of AUTOMATION_FIELDS) {
      if (k in next) {
        delete next[k]
        changed = true
      }
    }
  }
  return { next, changed }
}

function onPatchIdentity(patch: (cur: Record<string, unknown>) => Record<string, unknown>) {
  let base: Record<string, unknown> = { ...draftModel.value }
  if (editing.value && !identityTouched.value && remoteAccount.value) {
    const rem = remoteAccount.value
    base = {
      ...base,
      user_agent: rem.user_agent ?? '',
      originator: rem.originator ?? '',
      pin_user_agent_version: Boolean(rem.pin_user_agent_version),
      ...(rem.installation_id ? { installation_id: rem.installation_id } : {})
    }
  }
  identityTouched.value = true
  const patched = patch(base)
  if (editing.value) {
    if (typeof patched.user_agent !== 'string') patched.user_agent = ''
    if (typeof patched.originator !== 'string') patched.originator = ''
  }
  emitModelUpdate(pruneUntouchedRemoteFields(patched).next)
}

function onPatchAutomation(patch: (cur: Record<string, unknown>) => Record<string, unknown>) {
  let base: Record<string, unknown> = { ...draftModel.value }
  if (editing.value && !automationTouched.value && remoteAccount.value) {
    const rem = remoteAccount.value
    base = {
      ...base,
      auto_reset_mode: rem.auto_reset_mode ?? 'inherit',
      auto_credits_mode: rem.auto_credits_mode ?? 'inherit'
    }
    if (rem.auto_reset_threshold_dir === 'gte' || rem.auto_reset_threshold_dir === 'lte') {
      base.auto_reset_threshold_dir = rem.auto_reset_threshold_dir
    } else {
      delete base.auto_reset_threshold_dir
    }
    if (typeof rem.auto_reset_days === 'number' && Number.isFinite(rem.auto_reset_days)) {
      base.auto_reset_days = rem.auto_reset_days
    } else {
      delete base.auto_reset_days
    }
  }
  automationTouched.value = true
  emitModelUpdate(pruneUntouchedRemoteFields(patch(base)).next)
}

function onBusy(busy: boolean) {
  flowBusy.value = busy
  if (busy) localError.value = ''
}

function onAuthorized(creds: CodexCredentials) {
  fresh.value = creds
  flowBusy.value = false
  localError.value = ''
  if (!props.account?.id) {
    const rem =
      typeof creds.remote_account_id === 'number' && creds.remote_account_id > 0
        ? creds.remote_account_id
        : undefined
    const key = accountKeyOf(creds as unknown as Record<string, unknown>) || undefined
    if (rem || key) {
      pendingCreatedTarget.value = { remoteAccountId: rem, accountApiKey: key }
    }
  }
  emitModelUpdate(mergeCredentials(draftModel.value, creds, { keepExistingAgent: editing.value }))
}

function again() {
  const prevFresh = fresh.value
  fresh.value = null
  localError.value = ''
  emitModelUpdate(revertAuthorizedCredentials(original.value, draftModel.value, prevFresh))
  reauthOpen.value = editing.value && hasCurrent.value
}

function openReauth() {
  reauthOpen.value = true
  localError.value = ''
}

function cancelReauth() {
  reauthOpen.value = false
  flowBusy.value = false
}

async function validate(): Promise<boolean> {
  const candidate = hasAccountKey(props.modelValue) ? props.modelValue : draftModel.value
  if (hasAccountKey(candidate)) {
    localError.value = ''
    const clientOk = validateClientDraft(displayModel.value)
    const formOk = await form.validate()
    if (!clientOk || !formOk) return false
    const pruned = pruneUntouchedRemoteFields(draftModel.value)
    if (pruned.changed) {
      emitModelUpdate(pruned.next)
      await nextTick()
    }
    return true
  }
  localError.value = flowBusy.value ? 'validate.inProgress' : 'validate.required'
  await nextTick()
  root.value?.scrollIntoView?.({ block: 'nearest', behavior: 'smooth' })
  return false
}

defineExpose({ validate })
</script>

<template>
  <div ref="root" data-testid="codex-auth-form" :data-type="type" :data-mode="mode">
    <SCredentialForm :form="form">
      <SAlert
        v-if="remoteWarning"
        tone="warning"
        dense
        :title="t('current.remoteWarningTitle')"
        data-testid="codex-remote-warning"
      >
        <span class="cx-break">{{ remoteWarning }}</span>
      </SAlert>

      <div v-if="hasCurrent && !fresh" class="cx-panel" data-testid="codex-current">
        <div class="cx-panel-head">
          <span class="cx-title">{{ t('current.title') }}</span>
          <SBadge v-if="current.plan" tone="accent" size="xs">{{ planLabel(current.plan) }}</SBadge>
        </div>
        <SDescriptions dense label-width="8rem">
          <SDescItem :label="t('current.email')" :value="current.email || t('current.unknown')" />
          <SDescItem :label="t('current.expires')">
            <template v-if="current.expiresAt">
              <span class="cx-num" data-testid="codex-current-expires">{{ formatTime(current.expiresAt) }}</span>
              <span v-if="current.expiresAt < Date.now()" class="cx-muted cx-ml">{{ t('current.expired') }}</span>
            </template>
            <span v-else class="cx-muted" data-testid="codex-current-expires">{{ t('current.managedAutoRefresh') }}</span>
          </SDescItem>
          <SDescItem :label="t('subscription.until')">
            <CodexSubscriptionExpiry :sub="currentSubscription" />
          </SDescItem>
          <SDescItem v-if="current.accountId" :label="t('current.accountId')" :value="current.accountId" mono />
          <SDescItem
            v-if="current.remoteAccountId"
            :label="t('current.remoteAccountId')"
            :value="`#${current.remoteAccountId}`"
            mono
          />
        </SDescriptions>
        <div class="cx-actions">
          <SButton v-if="!reauthOpen" size="sm" icon="refresh" data-testid="codex-reauth" @click="openReauth">
            {{ t('current.reauth') }}
          </SButton>
          <SButton v-else size="sm" variant="ghost" data-testid="codex-reauth-cancel" @click="cancelReauth">
            {{ t('current.cancelReauth') }}
          </SButton>
        </div>
        <SHint size="xs">{{ reauthOpen ? t('current.reauthHint') : t('current.kept') }}</SHint>
      </div>

      <SAlert
        v-if="fresh"
        tone="success"
        :title="hasCurrent ? t('done.titleReauth') : t('done.title')"
        data-testid="codex-authorized"
      >
        <span v-if="freshSummary.email" class="cx-break" data-testid="codex-authorized-email">{{
          freshSummary.plan
            ? t('done.detail', { email: freshSummary.email, plan: planLabel(freshSummary.plan) })
            : freshSummary.email
        }}</span>
        <span v-else>{{ t('done.noEmail') }}</span>
        <span v-if="freshSummary.expiresAt" class="cx-sub cx-num">
          {{ t('current.expires') }}: {{ formatTime(freshSummary.expiresAt) }}
        </span>
        <span v-if="freshSummary.remoteAccountId" class="cx-sub cx-num" data-testid="codex-authorized-remote-id">
          {{ t('current.remoteAccountId') }}: #{{ freshSummary.remoteAccountId }}
        </span>
        <template #actions>
          <SButton size="sm" variant="ghost" icon="refresh" data-testid="codex-again" @click="again">
            {{ t('done.again') }}
          </SButton>
        </template>
      </SAlert>

      <template v-if="showFlow">
        <UsageNotice />

        <div class="cx-panel" data-testid="codex-auth-panel">
          <div class="cx-panel-head cx-panel-head--between">
            <span class="cx-title">{{ t('auth.modeTitle') }}</span>
            <SSegmented
              v-model="authMethod"
              :options="authMethodOptions"
              :aria-label="t('auth.modeTitle')"
              size="sm"
              data-testid="codex-auth-method"
            />
          </div>

          <template v-if="authMethod === 'hub'">
            <DeviceFlow
              v-if="flow === 'device'"
              :key="`device-${type}`"
              :proxy-ticket="proxyTicket"
              :auth="hubAuthPayload"
              :before-start="validateBeforeFlow"
              @authorized="onAuthorized"
              @busy="onBusy"
            />
            <OAuthFlow
              v-else-if="flow === 'oauth'"
              :key="`oauth-${type}`"
              :proxy-ticket="proxyTicket"
              :auth="hubAuthPayload"
              :before-start="validateBeforeFlow"
              @authorized="onAuthorized"
              @busy="onBusy"
            />
          </template>

          <CodexKeyVerifyPanel
            v-else
            ref="keyPanel"
            :account-id="account?.id"
            @authorized="onAuthorized"
            @busy="onBusy"
          />
        </div>
      </template>

      <CodexAgentFields
        :account-id="account?.id"
        :account-type="type"
        :model-value="displayModel"
        :form="form"
        :local-agent-error="localAgentError && t(localAgentError)"
        :local-installation-error="localInstallationError && t(localInstallationError)"
        @patch-model="onPatchIdentity"
        @clear-local-error="onClearLocalError"
      />

      <CodexAutomationFields
        :account-id="account?.id"
        :model-value="displayModel"
        :form="form"
        :remote-credits="remoteAccount?.credits ?? null"
        @patch-model="onPatchAutomation"
      />

      <SAlert v-if="localError" tone="danger" dense data-testid="codex-validate-error">{{ t(localError) }}</SAlert>
    </SCredentialForm>
  </div>
</template>
