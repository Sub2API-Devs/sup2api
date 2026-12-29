<script setup lang="ts" generic="T">
// Sign-in in the browser: ask the Hub for a link, open it, paste the address it ends at.
// Slot options: what to choose before the link is made.
import { computed, ref, shallowRef, watch } from 'vue'
import { isApiError, type ProxyTicketSource } from '@sub2api/host'
import { SAlert, SButton, SCopyButton, SField, SHint, SInput, SSteps } from '@sub2api/ui'
import { callbackShape } from './callback'
import { safeExternalUrl } from './externalUrl'
import HubExternalLink from './HubExternalLink.vue'
import type { HubUi } from './hubUi'
import { useLatest } from './latest'

const props = defineProps<{
  ui: HubUi
  start: (ticket: string) => Promise<{ session_id: string; authorize_url: string }>
  exchange: (sessionId: string, callback: string, ticket: string) => Promise<T>
  /** A ticket of the proxy the account form has now, taken afresh for every call. */
  proxyTicket?: ProxyTicketSource
  /** The authorization code alone is accepted, too. */
  bareCode?: boolean
  /** Checked before each call; false stops it. */
  beforeStart?: () => boolean
}>()
const emit = defineEmits<{ (e: 'authorized', result: T): void; (e: 'busy', busy: boolean): void }>()

type Step = 'start' | 'exchange'
// The Hub no longer knows the login: only a new link helps.
const SESSION_GONE = new Set(['session_expired', 'access_denied'])

const t = props.ui.t
const session = shallowRef<{ id: string; url: string } | null>(null)
const callback = ref('')
const busy = ref<Step | ''>('')
// Raw failure: localized where it is shown, so it follows a language switch.
const failure = shallowRef<{ step: Step | 'session'; error: unknown } | null>(null)
const unsafe = ref(false)
const latest = useLatest()

const failureText = computed(() => {
  if (unsafe.value) return t('oauth.unsafeLink')
  return failure.value ? props.ui.errorMessage(failure.value.error, t('actionFailed')) : ''
})
const shape = computed(() => callbackShape(callback.value, { bareCode: props.bareCode }))
const shapeHint = computed(() => (shape.value === 'empty' || shape.value === 'ok' ? '' : t(`oauth.shape.${shape.value}`)))
const steps = computed(() => [
  { key: 'open', title: t('oauth.step1') },
  { key: 'paste', title: t('oauth.step2') }
])

watch(callback, () => {
  if (failure.value?.step === 'exchange') failure.value = null
})
watch(
  () => busy.value !== '' || session.value !== null,
  (v) => emit('busy', v),
  { flush: 'sync' }
)

/** Runs one call at a time; the answer to one given up is dropped. */
async function run<R>(step: Step, call: (ticket: string) => Promise<R>, done: (res: R) => void) {
  if (busy.value || props.beforeStart?.() === false) return
  const current = latest.next()
  busy.value = step
  failure.value = null
  unsafe.value = false
  try {
    const res = await call((await props.proxyTicket?.()) ?? '')
    if (!current()) return
    done(res)
  } catch (error) {
    if (!current()) return
    const gone = step === 'exchange' && isApiError(error) && SESSION_GONE.has(error.code)
    failure.value = { step: gone ? 'session' : step, error }
  } finally {
    if (current()) busy.value = ''
  }
}

const generate = () =>
  run('start', props.start, (started) => {
    const url = safeExternalUrl(started.authorize_url)
    callback.value = ''
    unsafe.value = !url
    session.value = url ? { id: started.session_id, url } : null
  })

async function complete() {
  const id = session.value?.id
  const answer = callback.value.trim()
  if (!id || !answer || shape.value === 'invalid') return
  await run(
    'exchange',
    (ticket) => props.exchange(id, answer, ticket),
    (result) => {
      session.value = null
      callback.value = ''
      busy.value = ''
      emit('authorized', result)
    }
  )
}
</script>

<template>
  <div :class="ui.cls('stack')" :data-testid="ui.id('oauth-flow')" :data-phase="session ? 'link' : busy || 'idle'">
    <SHint size="xs">{{ t('oauth.intro') }}</SHint>
    <slot name="options" :disabled="busy !== ''" />

    <div v-if="!session" :class="ui.cls('row')">
      <SButton variant="primary" icon="link" :loading="busy === 'start'" :data-testid="ui.id('oauth-start')" @click="generate">
        {{ t('oauth.generate') }}
      </SButton>
    </div>

    <SSteps v-else :steps="steps" direction="vertical" :current="callback.trim() ? 'paste' : 'open'">
      <template #step-open>
        <div :class="ui.cls('step-body')">
          <div :class="ui.cls('row-nowrap')">
            <SInput
              :model-value="session.url"
              readonly
              mono
              size="sm"
              :class="ui.cls('grow')"
              :aria-label="t('oauth.linkLabel')"
              :data-testid="ui.id('oauth-url')"
              @focus="($event.target as HTMLInputElement).select()"
            />
            <SCopyButton :text="session.url" :label="t('oauth.copyLink')" icon-only variant="secondary" size="sm" />
          </div>
          <div :class="ui.cls('row')">
            <HubExternalLink :ui="ui" :url="session.url" :label="t('oauth.openLink')" :testid="ui.id('oauth-open')" />
            <SButton
              size="xs"
              variant="ghost"
              icon="refresh"
              :loading="busy === 'start'"
              :disabled="busy === 'exchange'"
              :data-testid="ui.id('oauth-regenerate')"
              @click="generate"
            >
              {{ t('oauth.regenerate') }}
            </SButton>
          </div>
        </div>
      </template>
      <template #step-paste>
        <div :class="ui.cls('step-body')">
          <SAlert tone="info" dense icon="info" :data-testid="ui.id('oauth-note')">{{ t('oauth.redirectNote') }}</SAlert>
          <SField :label="t('oauth.callbackLabel')" size="sm">
            <div :class="ui.cls('row')">
              <SInput
                v-model="callback"
                mono
                :class="ui.cls('grow', 'min')"
                inputmode="url"
                autocomplete="off"
                :disabled="busy === 'exchange'"
                :placeholder="t('oauth.callbackPlaceholder')"
                :data-testid="ui.id('oauth-callback')"
                @keydown.enter.prevent="complete"
              />
              <SButton
                variant="primary"
                :loading="busy === 'exchange'"
                :disabled="!callback.trim() || shape === 'invalid'"
                :data-testid="ui.id('oauth-complete')"
                @click="complete"
              >
                {{ t('oauth.complete') }}
              </SButton>
            </div>
          </SField>
          <SHint v-if="shapeHint" tone="warning" size="xs" :data-testid="ui.id('oauth-shape')">{{ shapeHint }}</SHint>
        </div>
      </template>
    </SSteps>

    <SAlert v-if="failureText" tone="danger" dense :title="t('oauth.failed')" :data-testid="ui.id('oauth-error')">
      <span :class="ui.cls('break')">{{ failureText }}</span>
      <template v-if="failure && failure.step !== 'exchange'" #actions>
        <SButton size="sm" icon="refresh" :loading="busy === 'start'" :data-testid="ui.id('oauth-retry')" @click="generate">
          {{ failure.step === 'session' ? t('oauth.regenerate') : t('oauth.generate') }}
        </SButton>
      </template>
    </SAlert>
  </div>
</template>
