<script setup lang="ts">
// Always-visible per-account Upstream Identity & Installation ID panel
// (`data-testid="codex-agent"`), bound directly to CodexAuthForm's v-model.
import { computed, onScopeDispose } from 'vue'
import {
  SAlert,
  SButton,
  SField,
  SHint,
  SInput,
  SSegmented,
  useCredentialForm,
  type SelectOption
} from '@sub2api/ui'
import { useCodexHost } from './host'
import { agentOf, generateUUIDv4 } from './flow'
import { type PresetIdentity } from './presets/catalog'
import { defaultPresetIdentity } from './presets/selector'
import UserAgentPresetPicker from './UserAgentPresetPicker.vue'

type CredentialFormHandle = ReturnType<typeof useCredentialForm>

const props = defineProps<{
  accountId?: number
  accountType: string
  modelValue: Record<string, unknown>
  form: CredentialFormHandle
  localAgentError?: string
  localInstallationError?: string
}>()

const emit = defineEmits<{
  (e: 'patch-model', patch: (cur: Record<string, unknown>) => Record<string, unknown>): void
  (e: 'clear-local-error', field: 'agent' | 'installation_id'): void
}>()

const { t } = useCodexHost()

const releaseUA = props.form.claim('user_agent', () => t('agent.title'))
const releaseOrig = props.form.claim('originator', () => t('agent.title'))
onScopeDispose(() => {
  releaseUA()
  releaseOrig()
})

const agent = computed(() => agentOf(props.modelValue))
const pinVersion = computed(() => props.modelValue.pin_user_agent_version === true)
const installationIdValue = computed(() =>
  typeof props.modelValue.installation_id === 'string' ? props.modelValue.installation_id : ''
)

const agentError = computed(
  () => props.localAgentError || props.form.error('user_agent') || props.form.error('originator')
)
const installationError = computed(
  () => props.localInstallationError || props.form.error('installation_id')
)

type AgentConfigMode = 'global' | 'dedicated'
const agentMode = computed<AgentConfigMode>(() =>
  agent.value.user_agent.trim() === '' && agent.value.originator.trim() === '' ? 'global' : 'dedicated'
)
const agentModeOptions = computed<SelectOption[]>(() => [
  { value: 'global', label: t('agent.modeGlobal') },
  { value: 'dedicated', label: t('agent.modeDedicated') }
])

function setPinVersion(pinned: boolean) {
  emit('patch-model', (cur) => ({
    ...cur,
    pin_user_agent_version: pinned
  }))
}

function setIdentity(next: PresetIdentity, clearPin = false) {
  emit('patch-model', (cur) => {
    const nextModel: Record<string, unknown> = {
      ...cur,
      user_agent: next.userAgent,
      originator: next.originator
    }
    if (clearPin || (next.userAgent.trim() === '' && next.originator.trim() === '')) {
      nextModel.pin_user_agent_version = false
    }
    return nextModel
  })
  emit('clear-local-error', 'agent')
  props.form.clearValidate(['user_agent', 'originator'])
}

function onSelectAgentMode(raw: SelectOption['value']) {
  const nextMode = raw === 'dedicated' ? 'dedicated' : 'global'
  if (nextMode === 'global') {
    setIdentity({ userAgent: '', originator: '' }, true)
    return
  }
  if (agent.value.user_agent.trim() === '' && agent.value.originator.trim() === '') {
    setIdentity(defaultPresetIdentity())
  }
}

function setInstallationId(v: string) {
  emit('patch-model', (cur) => ({
    ...cur,
    installation_id: v
  }))
  emit('clear-local-error', 'installation_id')
  props.form.clearValidate('installation_id')
}

function regenerateInstallationId() {
  const next = generateUUIDv4()
  emit('patch-model', (cur) => ({
    ...cur,
    installation_id: next
  }))
  emit('clear-local-error', 'installation_id')
  props.form.clearValidate('installation_id')
}
</script>

<template>
  <div class="cx-panel" data-testid="codex-agent">
    <div class="cx-panel-head cx-panel-head--between">
      <span class="cx-title">{{ t('agent.title') }}</span>
      <SSegmented
        :model-value="agentMode"
        :options="agentModeOptions"
        :aria-label="t('agent.title')"
        size="sm"
        data-testid="codex-agent-mode"
        @update:model-value="onSelectAgentMode"
      />
    </div>

    <SHint v-if="agentMode === 'global'" size="xs" data-testid="codex-agent-global-hint">
      {{ t('agent.globalHint') }}
    </SHint>

    <UserAgentPresetPicker
      v-else
      :key="`${accountId ?? 'new'}-${accountType}`"
      :user-agent="agent.user_agent"
      :originator="agent.originator"
      :pin-version="pinVersion"
      allow-pin
      testid-prefix="codex-ua"
      @change="setIdentity"
      @update:pin-version="setPinVersion"
    />

    <SAlert v-if="agentError" tone="danger" dense data-testid="codex-agent-error">{{ agentError }}</SAlert>

    <SField
      prop="installation_id"
      :label="t('agent.installationId')"
      :hint="t('agent.installationIdHint')"
      :error="installationError || undefined"
      size="sm"
    >
      <div class="cx-link-row">
        <SInput
          :model-value="installationIdValue"
          mono
          class="cx-grow"
          autocomplete="off"
          spellcheck="false"
          placeholder="550e8400-e29b-41d4-a716-446655440000"
          data-testid="codex-installation-id"
          @update:model-value="setInstallationId(String($event ?? ''))"
        />
        <SButton
          size="sm"
          variant="secondary"
          icon="refresh"
          data-testid="codex-installation-id-regenerate"
          @click="regenerateInstallationId"
        >
          {{ t('agent.regenerateInstallationId') }}
        </SButton>
      </div>
    </SField>
  </div>
</template>
