<script setup lang="ts">
// Google OAuth in the browser: /auth/google/start, then the callback URL or code to /auth/google/exchange.
import { computed, ref, shallowRef, watch } from 'vue'
import { SAlert, SButton, SCopyButton, SField, SHint, SIcon, SInput, SLink, SSteps } from '@sub2api/ui'
import { safeExternalUrl } from '@subhub/plugin-ui'
import { googleCallbackShape } from '../caches'
import { exchangeGoogleOAuth, startGoogleOAuth, useAntigravityHost, type GoogleOAuthStart } from '../host'
import { usePanelCall, type AuthPanelEmits, type AuthPanelProps } from './authPanel'

const props = defineProps<AuthPanelProps>()
const emit = defineEmits<AuthPanelEmits>()
const { t } = useAntigravityHost()

const session = shallowRef<GoogleOAuthStart | null>(null)
const callbackUrl = ref('')
const { busy, failure, errorText, run } = usePanelCall<'start' | 'exchange'>()

// The link comes from the hub and is opened from the console: https only.
const authorizeUrl = computed(() => safeExternalUrl(session.value?.authorize_url))
const callbackShape = computed(() => googleCallbackShape(callbackUrl.value))
const callbackShapeHint = computed(() =>
  callbackShape.value === 'invalid' || callbackShape.value === 'denied' || callbackShape.value === 'no_code'
    ? t(`oauth.shape.${callbackShape.value}`)
    : ''
)
const steps = computed(() => [
  { key: 'open', title: t('oauth.step1') },
  { key: 'paste', title: t('oauth.step2') }
])

watch(callbackUrl, (v) => {
  if (v) failure.value = null
})
watch(
  () => busy.value !== '' || session.value !== null,
  (v) => emit('busy', v)
)

async function start() {
  await run(
    'start',
    async () => startGoogleOAuth(props.payload, await props.proxyTicket?.()),
    (started) => {
      callbackUrl.value = ''
      session.value = started
      if (authorizeUrl.value) return
      session.value = null
      failure.value = t('oauth.unsafeLink')
    }
  )
}

async function complete() {
  const id = session.value?.session_id
  const url = callbackUrl.value.trim()
  if (!id || !url) return
  await run(
    'exchange',
    async () => exchangeGoogleOAuth(id, url, props.payload, await props.proxyTicket?.()),
    (res) => {
      session.value = null
      callbackUrl.value = ''
      emit('authorized', res)
    }
  )
}
</script>

<template>
  <div class="antigravity-stack" data-testid="antigravity-oauth-flow">
    <SHint size="xs">{{ t('oauth.intro') }}</SHint>

    <div v-if="!session" class="antigravity-row">
      <SButton
        variant="primary"
        icon="link"
        :loading="busy === 'start'"
        data-testid="antigravity-oauth-start"
        @click="start"
      >
        {{ t('oauth.generate') }}
      </SButton>
    </div>

    <SSteps v-else :steps="steps" direction="vertical" :current="callbackUrl.trim() ? 'paste' : 'open'">
      <template #step-open>
        <div class="antigravity-step-body">
          <div class="antigravity-row-nowrap">
            <SInput
              :model-value="authorizeUrl"
              readonly
              mono
              size="sm"
              class="antigravity-grow"
              :aria-label="t('oauth.linkLabel')"
              data-testid="antigravity-oauth-url"
            />
            <SCopyButton
              :text="authorizeUrl"
              :label="t('oauth.copyLink')"
              icon-only
              variant="secondary"
              size="sm"
            />
          </div>
          <div class="antigravity-row">
            <SLink :href="authorizeUrl" external class="antigravity-link" data-testid="antigravity-oauth-open">
              <SIcon name="external" class="antigravity-icon" />{{ t('oauth.openLink') }}
            </SLink>
            <SButton
              size="xs"
              variant="ghost"
              icon="refresh"
              :loading="busy === 'start'"
              :disabled="busy === 'exchange'"
              data-testid="antigravity-oauth-regenerate"
              @click="start"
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
                v-model="callbackUrl"
                mono
                class="antigravity-grow antigravity-min"
                autocomplete="off"
                :disabled="busy === 'exchange'"
                :placeholder="t('oauth.callbackPlaceholder')"
                data-testid="antigravity-oauth-callback"
                @keydown.enter.prevent="complete"
              />
              <SButton
                variant="primary"
                :loading="busy === 'exchange'"
                :disabled="!callbackUrl.trim() || callbackShape === 'invalid'"
                data-testid="antigravity-oauth-complete"
                @click="complete"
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

    <SAlert v-if="errorText" tone="danger" dense :title="t('oauth.failed')" data-testid="antigravity-oauth-error">
      <span class="antigravity-break">{{ errorText }}</span>
    </SAlert>
  </div>
</template>
