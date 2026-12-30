<script setup lang="ts">
// The parameters of an account Grok Hub keeps.
import { SButton, SField, SInput } from '@sub2api/ui'
import { generateAgentUuidV5 } from '@subhub/plugin-ui'
import { paramProblem, type ParamField } from './flow'
import { localizeMessage, useGrokBuildHost, type AccountParams } from './host'

const props = defineProps<{ params: AccountParams; errors?: Record<string, string>; disabled: boolean }>()
const emit = defineEmits<{ (e: 'change', field: ParamField, value: string): void }>()

const { t } = useGrokBuildHost()

function errorOf(field: ParamField): string {
  const problem = paramProblem(field, props.params[field])
  return problem ? t(problem) : localizeMessage(props.errors?.[field] ?? '')
}
const set = (field: ParamField, value: unknown) => emit('change', field, String(value ?? ''))
</script>

<template>
  <fieldset class="grok-build-fieldset" :disabled="disabled" data-testid="grok-build-params">
    <SField :label="t('auth.agentIdLabel')" :hint="t('auth.agentIdHint')" :error="errorOf('agent_id')">
      <div class="grok-build-row">
        <SInput
          :model-value="params.agent_id"
          mono
          class="grok-build-grow"
          autocomplete="off"
          spellcheck="false"
          placeholder="550e8400-e29b-41d4-a716-446655440000"
          data-testid="grok-build-agent-id"
          @update:model-value="set('agent_id', $event)"
        />
        <SButton
          type="button"
          size="sm"
          variant="secondary"
          icon="refresh"
          :disabled="disabled"
          data-testid="grok-build-agent-id-regenerate"
          @click="set('agent_id', generateAgentUuidV5())"
        >
          {{ t('auth.regenerateAgentId') }}
        </SButton>
      </div>
    </SField>
    <SField :label="t('auth.baseUrlLabel')" :hint="t('auth.baseUrlHint')" :error="errorOf('base_url')">
      <SInput
        :model-value="params.base_url"
        mono
        autocomplete="off"
        placeholder="https://cli-chat-proxy.grok.com/v1"
        data-testid="grok-build-base-url"
        @update:model-value="set('base_url', $event)"
      />
    </SField>
    <SField :label="t('auth.clientVersionLabel')" :error="errorOf('client_version')">
      <SInput
        :model-value="params.client_version"
        mono
        autocomplete="off"
        placeholder="1.0.45"
        data-testid="grok-build-client-version"
        @update:model-value="set('client_version', $event)"
      />
    </SField>
    <SField :label="t('auth.clientIdentifierLabel')" :error="errorOf('client_identifier')">
      <SInput
        :model-value="params.client_identifier"
        mono
        autocomplete="off"
        placeholder="grok-shell"
        data-testid="grok-build-client-identifier"
        @update:model-value="set('client_identifier', $event)"
      />
    </SField>
    <SField :label="t('auth.userAgentLabel')" :hint="t('auth.identityHint')" :error="errorOf('user_agent')">
      <SInput
        :model-value="params.user_agent"
        mono
        autocomplete="off"
        placeholder="grok-shell/1.0.45 (linux; x86_64)"
        data-testid="grok-build-user-agent"
        @update:model-value="set('user_agent', $event)"
      />
    </SField>
  </fieldset>
</template>
