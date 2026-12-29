<script setup lang="ts" generic="T">
// Binds the account to one the Hub already has, by the key of that account.
import { computed, ref, shallowRef, watch } from 'vue'
import { SAlert, SButton, SField, SHint, SInput } from '@sub2api/ui'
import type { HubRules } from './hubRules'
import type { HubUi } from './hubUi'
import { useLatest } from './latest'

const props = defineProps<{
  ui: HubUi
  rules: HubRules
  verify: (accountKey: string) => Promise<T>
  /** The account being edited: another one starts afresh. */
  accountId?: number
}>()
const emit = defineEmits<{ (e: 'authorized', result: T): void; (e: 'busy', busy: boolean): void }>()

const t = props.ui.t
const key = ref('')
const invalid = ref(false)
const busy = ref(false)
// Raw failure: localized where it is shown, so it follows a language switch.
const failure = shallowRef<unknown>(null)
const failureText = computed(() => (failure.value ? props.ui.errorMessage(failure.value, t('actionFailed')) : ''))
const latest = useLatest()

function setBusy(v: boolean) {
  if (busy.value === v) return
  busy.value = v
  emit('busy', v)
}

function reset() {
  latest.cancel()
  key.value = ''
  invalid.value = false
  failure.value = null
  setBusy(false)
}
watch(() => props.accountId, reset, { flush: 'sync' })
watch(key, () => {
  invalid.value = false
  failure.value = null
})

async function onVerify() {
  const value = key.value.trim()
  if (!value || busy.value) return
  failure.value = null
  invalid.value = !props.rules.isAccountKey(value)
  if (invalid.value) return
  const current = latest.next()
  setBusy(true)
  try {
    const result = await props.verify(value)
    if (!current()) return
    reset()
    emit('authorized', result)
  } catch (e) {
    if (!current()) return
    failure.value = e
    setBusy(false)
  }
}

defineExpose({ reset })
</script>

<template>
  <div :class="ui.cls('stack')" :data-testid="ui.id('key-flow')">
    <SHint size="xs">{{ t('auth.keyIntro') }}</SHint>
    <SField
      :label="t('auth.accountApiKey')"
      :hint="t('auth.accountApiKeyHint')"
      :error="invalid ? t('auth.accountApiKeyInvalid') : undefined"
      size="sm"
    >
      <div :class="ui.cls('row')">
        <SInput
          v-model="key"
          type="password"
          revealable
          mono
          :class="ui.cls('grow', 'min')"
          autocomplete="new-password"
          spellcheck="false"
          :disabled="busy"
          :placeholder="`${rules.accountPrefix}...`"
          :data-testid="ui.id('key-input')"
          @keydown.enter.prevent="onVerify"
        />
        <SButton
          variant="primary"
          icon="check"
          :loading="busy"
          :disabled="!key.trim()"
          :data-testid="ui.id('key-verify')"
          @click="onVerify"
        >
          {{ t('auth.verifyKey') }}
        </SButton>
      </div>
    </SField>
    <SAlert v-if="failureText" tone="danger" dense :title="t('auth.verifyFailed')" :data-testid="ui.id('key-error')">
      <span :class="ui.cls('break')">{{ failureText }}</span>
    </SAlert>
  </div>
</template>
