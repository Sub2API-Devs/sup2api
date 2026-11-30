<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import {
  nativeAccountFormProps,
  SAlert,
  SBadge,
  SButton,
  SDescItem,
  SDescriptions,
  SField,
  SInput,
} from '@sub2api/ui'
import { useGrokBuildHost, type GrokCredentials, type IdentityOverrides } from './host'
import {
  applyFormSettings,
  generateUUIDv4,
  GROK_IDENTITY_FIELDS,
  hasAccountToken,
  isValidAgentId,
  isValidBaseUrl,
  isValidHeaderField,
  mergeAuthorizedCredentials,
  revertAuthorizedCredentials,
  strOf,
  unclaimedServerErrors,
  type GrokIdentityField,
} from './flow'
import GrokDeviceFlow from './GrokDeviceFlow.vue'
import GrokOAuthFlow from './GrokOAuthFlow.vue'
import GrokSsoFlow from './GrokSsoFlow.vue'

const props = defineProps(nativeAccountFormProps)
const emit = defineEmits<{ (e: 'update:modelValue', value: Record<string, unknown>): void }>()

const host = useGrokBuildHost()
const t = host.t

const type = computed(() => props.accountType?.type ?? '')
const editing = computed(() => props.mode === 'edit')

const baseUrlInput = ref(strOf(props.modelValue, 'base_url'))
const clientVersionInput = ref(strOf(props.modelValue, 'client_version'))
const clientIdentifierInput = ref(strOf(props.modelValue, 'client_identifier'))
const userAgentInput = ref(strOf(props.modelValue, 'user_agent'))
const agentIdInput = ref(strOf(props.modelValue, 'agent_id'))

function initModelWithAgentId(raw: Record<string, unknown> | null | undefined): Record<string, unknown> {
  const base: Record<string, unknown> = { ...(raw || {}) }
  baseUrlInput.value = strOf(base, 'base_url')
  clientVersionInput.value = strOf(base, 'client_version')
  clientIdentifierInput.value = strOf(base, 'client_identifier')
  userAgentInput.value = strOf(base, 'user_agent')
  const curAgent = strOf(base, 'agent_id').trim()
  if (props.mode === 'create' && !curAgent) {
    const generated = generateUUIDv4()
    agentIdInput.value = generated
    const next = { ...base, agent_id: generated }
    emit('update:modelValue', next)
    return next
  }
  agentIdInput.value = strOf(base, 'agent_id')
  return base
}

const original = ref<Record<string, unknown>>(initModelWithAgentId(props.modelValue))
const fresh = ref<GrokCredentials | null>(null)
const reauthOpen = ref(false)
const flowBusy = ref(false)
const localError = ref('')

const currentOverrides = computed<IdentityOverrides>(() => ({
  client_version: clientVersionInput.value,
  client_identifier: clientIdentifierInput.value,
  user_agent: userAgentInput.value,
  agent_id: agentIdInput.value,
}))

const hasOriginalToken = computed(() => editing.value && hasAccountToken(original.value))
const hasToken = computed(() => hasAccountToken(props.modelValue) || Boolean(fresh.value?.access_token))
const showFlow = computed(() => !fresh.value && (!hasOriginalToken.value || reauthOpen.value))

const currentEmail = computed(() => strOf(fresh.value as Record<string, unknown> | null, 'email') || strOf(props.modelValue, 'email'))
const currentUserId = computed(() => strOf(fresh.value as Record<string, unknown> | null, 'user_id') || strOf(props.modelValue, 'user_id'))
const currentTeamId = computed(() => strOf(fresh.value as Record<string, unknown> | null, 'team_id') || strOf(props.modelValue, 'team_id'))

const baseUrlError = computed(() =>
  (!isValidBaseUrl(baseUrlInput.value) ? t('auth.baseUrlInvalid') : '') || props.errors?.base_url || ''
)

const agentIdError = computed(() =>
  (!isValidAgentId(agentIdInput.value) ? t('auth.agentIdInvalid') : '') || props.errors?.agent_id || ''
)

function headerFieldError(field: GrokIdentityField, val: string): string {
  if (!isValidHeaderField(val)) return t('auth.headerInvalid')
  return props.errors?.[field] || ''
}

const unclaimedErrors = computed(() => unclaimedServerErrors(props.errors))

watch(
  () => [props.account?.id, type.value] as const,
  () => {
    original.value = initModelWithAgentId(props.modelValue)
    fresh.value = null
    reauthOpen.value = false
    flowBusy.value = false
    localError.value = ''
  }
)

watch(
  () => props.modelValue,
  (v) => {
    if (fresh.value && !hasAccountToken(v)) {
      fresh.value = null
    }
    if (props.mode === 'create' && v && Object.keys(v).length === 0) {
      original.value = initModelWithAgentId(v)
      return
    }
    if (v && 'agent_id' in v && strOf(v, 'agent_id') !== agentIdInput.value) {
      agentIdInput.value = strOf(v, 'agent_id')
    }
  }
)

function syncSettings(patch: Record<string, unknown> = {}) {
  const base: Record<string, unknown> = { ...(props.modelValue || {}), ...patch }
  emit('update:modelValue', applyFormSettings(base, baseUrlInput.value, currentOverrides.value, agentIdInput.value))
}

function onBaseUrlChange(val: unknown) {
  baseUrlInput.value = String(val ?? '')
  syncSettings()
}

function onAgentIdChange(val: unknown) {
  agentIdInput.value = String(val ?? '')
  syncSettings()
}

function regenerateAgentId() {
  agentIdInput.value = generateUUIDv4()
  syncSettings()
}

function onClientVersionChange(val: unknown) {
  clientVersionInput.value = String(val ?? '')
  syncSettings()
}

function onClientIdentifierChange(val: unknown) {
  clientIdentifierInput.value = String(val ?? '')
  syncSettings()
}

function onUserAgentChange(val: unknown) {
  userAgentInput.value = String(val ?? '')
  syncSettings()
}

function onAuthorized(creds: GrokCredentials) {
  fresh.value = creds
  reauthOpen.value = false
  flowBusy.value = false
  localError.value = ''
  const merged = mergeAuthorizedCredentials(
    props.modelValue,
    creds,
    baseUrlInput.value,
    currentOverrides.value,
    agentIdInput.value
  )
  if (typeof merged.agent_id === 'string') {
    agentIdInput.value = merged.agent_id
  }
  emit('update:modelValue', merged)
}

function onFlowBusy(busy: boolean) {
  flowBusy.value = busy
  if (busy) localError.value = ''
}

function openReauth() {
  if (fresh.value) {
    fresh.value = null
    const origAgent = strOf(original.value, 'agent_id')
    if (!editing.value || origAgent) {
      agentIdInput.value = agentIdInput.value || origAgent
    }
    emit(
      'update:modelValue',
      revertAuthorizedCredentials(original.value, baseUrlInput.value, currentOverrides.value, agentIdInput.value)
    )
  }
  reauthOpen.value = true
  localError.value = ''
}

function cancelReauth() {
  fresh.value = null
  reauthOpen.value = false
  flowBusy.value = false
  localError.value = ''
  const revertAgent = editing.value ? strOf(original.value, 'agent_id') : agentIdInput.value
  agentIdInput.value = revertAgent
  emit(
    'update:modelValue',
    revertAuthorizedCredentials(original.value, baseUrlInput.value, currentOverrides.value, revertAgent)
  )
}

function validate(): boolean {
  localError.value = ''
  if (!isValidBaseUrl(baseUrlInput.value)) return false
  if (!isValidAgentId(agentIdInput.value)) return false
  const vals: Record<GrokIdentityField, string> = {
    client_version: clientVersionInput.value,
    client_identifier: clientIdentifierInput.value,
    user_agent: userAgentInput.value,
  }
  if (!GROK_IDENTITY_FIELDS.every((f) => isValidHeaderField(vals[f]))) {
    return false
  }
  if (!hasToken.value) {
    localError.value = t('auth.needAuth')
    return false
  }
  return true
}

defineExpose({ validate })
</script>

<template>
  <div class="grok-build-stack" data-testid="grok-build-auth-form" :data-type="type" :data-mode="mode">
    <SAlert v-if="localError" tone="danger" dense data-testid="grok-build-validate-error">{{ localError }}</SAlert>

    <SAlert
      v-if="unclaimedErrors.length"
      tone="danger"
      dense
      :title="t('auth.serverErrors')"
      data-testid="grok-build-server-errors"
    >
      <ul class="grok-build-list">
        <li v-for="[field, message] in unclaimedErrors" :key="field">
          <code v-if="field" class="grok-build-field-code">{{ field }}</code>
          {{ message }}
        </li>
      </ul>
    </SAlert>

    <div v-if="!showFlow && hasToken" class="grok-build-panel" data-testid="grok-build-authorized">
      <div class="grok-build-row">
        <SBadge tone="success">{{ t('auth.authorized') }}</SBadge>
        <SButton type="button" size="sm" variant="secondary" data-testid="grok-build-reauthorize" @click="openReauth">
          {{ t('auth.reauthorize') }}
        </SButton>
        <SButton
          v-if="fresh && hasOriginalToken"
          type="button"
          size="sm"
          variant="ghost"
          data-testid="grok-build-cancel-reauth"
          @click="cancelReauth"
        >
          {{ t('auth.cancelReauth') }}
        </SButton>
      </div>
      <SDescriptions v-if="currentEmail || currentUserId || currentTeamId" dense>
        <SDescItem v-if="currentEmail" :label="t('auth.email')">{{ currentEmail }}</SDescItem>
        <SDescItem v-if="currentUserId" :label="t('auth.userId')" mono>{{ currentUserId }}</SDescItem>
        <SDescItem v-if="currentTeamId" :label="t('auth.teamId')" mono>{{ currentTeamId }}</SDescItem>
      </SDescriptions>
    </div>

    <div v-else class="grok-build-panel">
      <div v-if="hasOriginalToken" class="grok-build-row">
        <SButton type="button" size="sm" variant="ghost" data-testid="grok-build-cancel-reauth" @click="cancelReauth">
          {{ t('auth.cancelReauth') }}
        </SButton>
      </div>

      <GrokOAuthFlow
        v-if="type === 'grok_oauth'"
        :key="`oauth-${account?.id ?? 'new'}`"
        :proxy-ticket="proxyTicket"
        :overrides="currentOverrides"
        @authorized="onAuthorized"
        @busy="onFlowBusy"
      />
      <GrokDeviceFlow
        v-else-if="type === 'grok_device'"
        :key="`device-${account?.id ?? 'new'}`"
        :proxy-ticket="proxyTicket"
        :overrides="currentOverrides"
        @authorized="onAuthorized"
        @busy="onFlowBusy"
      />
      <GrokSsoFlow
        v-else-if="type === 'grok_sso'"
        :key="`sso-${account?.id ?? 'new'}`"
        :proxy-ticket="proxyTicket"
        :overrides="currentOverrides"
        @authorized="onAuthorized"
        @busy="onFlowBusy"
      />
    </div>

    <SField :label="t('auth.agentIdLabel')" :hint="t('auth.agentIdHint')" :error="agentIdError">
      <div class="grok-build-row">
        <SInput
          :model-value="agentIdInput"
          mono
          class="grok-build-grow"
          autocomplete="off"
          spellcheck="false"
          placeholder="550e8400-e29b-41d4-a716-446655440000"
          data-testid="grok-build-agent-id"
          @update:model-value="onAgentIdChange"
        />
        <SButton
          type="button"
          size="sm"
          variant="secondary"
          icon="refresh"
          data-testid="grok-build-agent-id-regenerate"
          @click="regenerateAgentId"
        >
          {{ t('auth.regenerateAgentId') }}
        </SButton>
      </div>
    </SField>

    <SField :label="t('auth.baseUrlLabel')" :hint="t('auth.baseUrlHint')" :error="baseUrlError">
      <SInput
        :model-value="baseUrlInput"
        mono
        autocomplete="off"
        placeholder="https://cli-chat-proxy.grok.com/v1"
        data-testid="grok-build-base-url"
        @update:model-value="onBaseUrlChange"
      />
    </SField>

    <SField
      :label="t('auth.clientVersionLabel')"
      :error="headerFieldError('client_version', clientVersionInput)"
    >
      <SInput
        :model-value="clientVersionInput"
        mono
        autocomplete="off"
        placeholder="1.0.45"
        data-testid="grok-build-client-version"
        @update:model-value="onClientVersionChange"
      />
    </SField>
    <SField
      :label="t('auth.clientIdentifierLabel')"
      :error="headerFieldError('client_identifier', clientIdentifierInput)"
    >
      <SInput
        :model-value="clientIdentifierInput"
        mono
        autocomplete="off"
        placeholder="grok-shell"
        data-testid="grok-build-client-identifier"
        @update:model-value="onClientIdentifierChange"
      />
    </SField>
    <SField
      :label="t('auth.userAgentLabel')"
      :hint="t('auth.identityOverrideHint')"
      :error="headerFieldError('user_agent', userAgentInput)"
    >
      <SInput
        :model-value="userAgentInput"
        mono
        autocomplete="off"
        placeholder="grok-shell/1.0.45 (linux; x86_64)"
        data-testid="grok-build-user-agent"
        @update:model-value="onUserAgentChange"
      />
    </SField>
  </div>
</template>
