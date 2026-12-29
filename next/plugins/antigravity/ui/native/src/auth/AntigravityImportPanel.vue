<script setup lang="ts">
// Import of a Google refresh token or exported OAuth JSON: /auth/token/import.
import { computed, ref, shallowRef, watch } from 'vue'
import { SAlert, SButton, SField, SHint, SInput, STextarea } from '@sub2api/ui'
import { useLatest } from '@subhub/plugin-ui'
import { errorMessage, importRefreshToken, useAntigravityHost } from '../host'
import type { AuthPanelEmits, AuthPanelProps } from './authPanel'

const props = defineProps<AuthPanelProps>()
const emit = defineEmits<AuthPanelEmits>()
const { t } = useAntigravityHost()

const rawInput = ref('')
const email = ref('')
const busy = ref(false)
const failure = shallowRef<unknown>(null)
const errorText = computed(() => (failure.value === null ? '' : errorMessage(failure.value, t('actionFailed'))))
const latest = useLatest()

watch(rawInput, () => {
  failure.value = null
})
watch(busy, (v) => emit('busy', v))

async function submit() {
  const raw = rawInput.value.trim()
  const hint = email.value.trim()
  if (!raw || busy.value) return
  const current = latest.next()
  busy.value = true
  failure.value = null
  try {
    const payload = { ...props.payload, raw_input: raw, ...(hint ? { email: hint } : {}) }
    const res = await importRefreshToken(payload, await props.proxyTicket?.())
    if (!current()) return
    rawInput.value = ''
    email.value = ''
    emit('authorized', res)
  } catch (e) {
    if (current()) failure.value = e
  } finally {
    if (current()) busy.value = false
  }
}
</script>

<template>
  <div class="antigravity-stack" data-testid="antigravity-import-flow">
    <SHint size="xs">{{ t('auth.importIntro') }}</SHint>
    <SField :label="t('auth.importInputLabel')" :hint="t('auth.importInputHint')" size="sm">
      <STextarea
        v-model="rawInput"
        mono
        :rows="4"
        :disabled="busy"
        :placeholder="t('auth.importPlaceholder')"
        data-testid="antigravity-import-input"
      />
    </SField>
    <SField :label="t('auth.importEmailLabel')" size="sm">
      <SInput
        v-model="email"
        :disabled="busy"
        :placeholder="t('auth.importEmailPlaceholder')"
        data-testid="antigravity-import-email"
      />
    </SField>
    <div class="antigravity-row">
      <SButton
        variant="primary"
        icon="check"
        :loading="busy"
        :disabled="!rawInput.trim()"
        data-testid="antigravity-import-submit"
        @click="submit"
      >
        {{ t('auth.importSubmit') }}
      </SButton>
    </div>
    <SAlert v-if="errorText" tone="danger" dense :title="t('auth.importFailed')" data-testid="antigravity-import-error">
      <span class="antigravity-break">{{ errorText }}</span>
    </SAlert>
  </div>
</template>
