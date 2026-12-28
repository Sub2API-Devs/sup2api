<script setup lang="ts">
// Direct cxh_ak_... key verification panel extracted from CodexAuthForm.vue.
import { ref, watch } from 'vue'
import { SAlert, SButton, SField, SHint, SInput } from '@sub2api/ui'
import { errorMessage, useCodexHost, verifyAccountKey, type CodexCredentials } from './host'
import { isValidHubApiKey } from './settings'

const props = defineProps<{
  accountId?: number
}>()

const emit = defineEmits<{
  (e: 'authorized', creds: CodexCredentials): void
  (e: 'busy', busy: boolean): void
}>()

const { t } = useCodexHost()

const directApiKey = ref('')
const keyInputError = ref('')
const verifyingKey = ref(false)
const verifyError = ref('')

function reset() {
  directApiKey.value = ''
  keyInputError.value = ''
  verifyingKey.value = false
  verifyError.value = ''
}

watch(
  () => props.accountId,
  () => {
    reset()
  }
)

watch(directApiKey, () => {
  if (keyInputError.value) keyInputError.value = ''
  if (verifyError.value) verifyError.value = ''
})

async function onVerifyKey() {
  const key = directApiKey.value.trim()
  keyInputError.value = ''
  verifyError.value = ''
  if (!key) return
  if (!isValidHubApiKey(key)) {
    keyInputError.value = t('settings.hubApiKeyInvalid')
    return
  }
  verifyingKey.value = true
  emit('busy', true)
  try {
    const res = await verifyAccountKey({
      account_api_key: key,
      ...(props.accountId ? { account_id: props.accountId } : {})
    })
    directApiKey.value = ''
    emit('authorized', res.credentials)
  } catch (e) {
    verifyError.value = errorMessage(e, t('actionFailed'))
    emit('busy', false)
  } finally {
    verifyingKey.value = false
  }
}

defineExpose({ reset })
</script>

<template>
  <div class="cx-flow" data-testid="codex-key-flow">
    <SHint size="xs">{{ t('auth.keyIntro') }}</SHint>
    <SField
      :label="t('auth.accountApiKey')"
      :hint="t('auth.accountApiKeyHint')"
      :error="keyInputError || undefined"
      size="sm"
    >
      <div class="cx-link-row cx-wrap">
        <SInput
          v-model="directApiKey"
          type="password"
          revealable
          mono
          class="cx-grow cx-min"
          autocomplete="new-password"
          spellcheck="false"
          :disabled="verifyingKey"
          placeholder="cxh_ak_..."
          data-testid="codex-key-input"
          @keydown.enter.prevent="onVerifyKey"
        />
        <SButton
          variant="primary"
          icon="check"
          :loading="verifyingKey"
          :disabled="!directApiKey.trim()"
          data-testid="codex-key-verify"
          @click="onVerifyKey"
        >
          {{ t('auth.verifyKey') }}
        </SButton>
      </div>
    </SField>
    <SAlert v-if="verifyError" tone="danger" dense :title="t('auth.verifyFailed')" data-testid="codex-key-error">
      <span class="cx-break">{{ verifyError }}</span>
    </SAlert>
  </div>
</template>
