<script setup lang="ts">
// Binding of an account the hub already has, by its agh_ak_... key: /auth/key/verify.
import { ref, watch } from 'vue'
import { SAlert, SButton, SField, SHint, SInput } from '@sub2api/ui'
import { useAntigravityHost, verifyAccountKey } from '../host'
import { isValidSecretKey } from '../settings'
import { usePanelCall, type AuthPanelEmits, type AuthPanelProps } from './authPanel'

const props = defineProps<AuthPanelProps>()
const emit = defineEmits<AuthPanelEmits>()
const { t } = useAntigravityHost()

const apiKey = ref('')
const invalid = ref(false)
const { busy, failure, errorText, run } = usePanelCall<'verify'>()

watch(apiKey, () => {
  invalid.value = false
  failure.value = null
})
watch(busy, (v) => emit('busy', v !== ''))

async function verify() {
  const key = apiKey.value.trim()
  if (!key) return
  invalid.value = !isValidSecretKey(key)
  if (invalid.value) return
  const accountId = props.payload.account_id
  await run(
    'verify',
    () => verifyAccountKey({ account_api_key: key, ...(accountId ? { account_id: accountId } : {}) }),
    (res) => {
      apiKey.value = ''
      emit('authorized', res)
    }
  )
}
</script>

<template>
  <div class="antigravity-stack" data-testid="antigravity-key-flow">
    <SHint size="xs">{{ t('auth.keyIntro') }}</SHint>
    <SField
      :label="t('auth.accountApiKey')"
      :hint="t('auth.accountApiKeyHint')"
      :error="invalid ? t('settings.hubApiKeyInvalid') : undefined"
      size="sm"
    >
      <div class="antigravity-row">
        <SInput
          v-model="apiKey"
          type="password"
          revealable
          mono
          class="antigravity-grow antigravity-min"
          autocomplete="new-password"
          spellcheck="false"
          :disabled="busy !== ''"
          placeholder="agh_ak_..."
          data-testid="antigravity-key-input"
          @keydown.enter.prevent="verify"
        />
        <SButton
          variant="primary"
          icon="check"
          :loading="busy !== ''"
          :disabled="!apiKey.trim()"
          data-testid="antigravity-key-verify"
          @click="verify"
        >
          {{ t('auth.verifyKey') }}
        </SButton>
      </div>
    </SField>
    <SAlert v-if="errorText" tone="danger" dense :title="t('auth.verifyFailed')" data-testid="antigravity-key-error">
      <span class="antigravity-break">{{ errorText }}</span>
    </SAlert>
  </div>
</template>
