<script setup lang="ts">
// Binds the account to one Grok Hub already has, by its gkh_ak_... key.
import { ref, watch } from 'vue'
import { SAlert, SButton, SField, SInput } from '@sub2api/ui'
import { errorMessage, useGrokBuildHost, verifyAccountKey, type AuthorizedAccount } from './host'
import { isValidHubKey } from './settings'

const emit = defineEmits<{ (e: 'authorized', account: AuthorizedAccount): void }>()

const { t } = useGrokBuildHost()
const key = ref('')
const invalid = ref(false)
const busy = ref(false)
const failure = ref<unknown>(null)

watch(key, () => {
  invalid.value = false
  failure.value = null
})

async function onVerify() {
  const value = key.value.trim()
  if (!value || busy.value) return
  if (!isValidHubKey(value, 'gkh_adm_')) {
    invalid.value = true
    return
  }
  busy.value = true
  failure.value = null
  try {
    emit('authorized', await verifyAccountKey(value))
  } catch (e) {
    failure.value = e
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <div class="grok-build-stack" data-testid="grok-build-key-flow">
    <SField :label="t('auth.keyLabel')" :hint="t('auth.keyHint')" :error="invalid ? t('auth.keyInvalid') : undefined">
      <SInput
        v-model="key"
        type="password"
        revealable
        mono
        autocomplete="new-password"
        spellcheck="false"
        placeholder="gkh_ak_..."
        :disabled="busy"
        data-testid="grok-build-key-input"
        @keydown.enter.prevent="onVerify"
      />
    </SField>
    <div class="grok-build-row">
      <SButton type="button" variant="primary" :loading="busy" :disabled="!key.trim()" data-testid="grok-build-key-verify" @click="onVerify">
        {{ t('auth.verifyKey') }}
      </SButton>
    </div>
    <SAlert v-if="failure" tone="danger" dense data-testid="grok-build-key-error">
      <span class="grok-build-break">{{ errorMessage(failure, t('actionFailed')) }}</span>
    </SAlert>
  </div>
</template>
