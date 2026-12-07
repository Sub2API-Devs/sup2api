<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import { SAlert, SBadge, SButton, SField, SHint, SInput, SFormModal, SSegmented, SSelect, SSwitch, STextarea } from '@sub2api/ui'
import AuditorDefaultsDrawer from './AuditorDefaultsDrawer.vue'
import ChannelEditModal from './ChannelEditModal.vue'
import JevQuestionsEditor from './JevQuestionsEditor.vue'
import { useCatalog } from './catalog'
import { applyErrorsOrToast, clearErrors, type FieldErrors } from './forms'
import { auditorConfig, auditorFormOf, fillDefaults, restoreDefaults, usesDefault } from './auditorForm'
import { DEFAULT_CHANNEL_TIMEOUT_MS, NEW_AUDITOR_TYPES, hasQuestions as typeHasQuestions } from './flowOps'
import { THRESHOLD_PRESETS, presetThresholds, thresholdOverrides, thresholdPresetOf } from './thresholdPresets'
import { callCostText, categoryLabel, enumLabel, enumOptions } from './format'
import { channelBody, fetchAuditor, saveAuditor, saveChannel, testChannel, toastError, useModHost } from './host'
import type { Auditor, AuditorDraft, AuditorTryTarget, AuditorType, ChannelType, Defaults, Protocol } from './types'

// Creates or edits an auditor (auditor null = new): OpenAI moderation
// thresholds with presets, Jev questions, an LLM verdict prompt, or an LLM
// question table (the Jev question editor without thresholds); bound to one
// channel of its type: the connection (原“渠道”, 0.16.0) is picked among the
// existing ones of the type (and edited or tested from here), or created
// inline and saved with the auditor. A new auditor cannot be an LLM question
// table (llm_questions, retired; an existing one stays editable). Jev and both LLM types have an image switch (the LLM
// model may not support images; off = text only). What the auditor leaves
// to the plugin's defaults (question table, LLM prompt and categories) is
// shown as its content, can be viewed side by side with the edits
// (AuditorDefaultsDrawer) and restored (auditorForm.ts). "Try" runs the unsaved edits. `readonly` shows
// the auditor without saving or trying (read users). The list row is shown
// at once and replaced by GET /auditors/:id unless the form was edited.
const props = defineProps<{ auditor: Auditor | null; defaults: Defaults | null; readonly?: boolean }>()
const open = defineModel<boolean>('open', { required: true })
const emit = defineEmits<{ (e: 'saved'): void; (e: 'try', target: AuditorTryTarget): void }>()
const host = useModHost()
const t = host.t
const catalog = useCatalog()

const CHANNEL_TYPE: Record<AuditorType, ChannelType> = { openai_moderation: 'openai_moderation', typesafe: 'typesafe', llm_verdict: 'llm', llm_questions: 'llm' }
const typeOptions = computed(() => enumOptions('auditorType', props.auditor?.type === 'llm_questions' ? [...NEW_AUDITOR_TYPES, 'llm_questions'] : NEW_AUDITOR_TYPES))
const toolChoiceOptions = ['required', 'function', 'auto'].map((v) => ({ value: v, label: v }))

const form = reactive(auditorFormOf(null))
const errs = reactive<FieldErrors>({})
const saving = ref(false)

const channelOptions = computed(() =>
  catalog.state.channels
    .filter((c) => c.type === CHANNEL_TYPE[form.type])
    .map((c) => ({
      value: c.id,
      label: `${c.name}${c.type === 'llm' && c.protocol ? ` · ${enumLabel('protocol', c.protocol)}` : ''}${c.enabled ? '' : ` (${t('disabled')})`}`
    }))
)
const firstChannel = () => Number(channelOptions.value[0]?.value || 0)

// ---- the connection: an existing channel, or a new one saved with the auditor
const PROTOCOLS: Protocol[] = ['openai_chat', 'openai_responses', 'anthropic']
const DEFAULT_MODEL: Record<ChannelType, string> = { openai_moderation: 'omni-moderation-latest', typesafe: 'jev-latest', llm: '' }
const protocolOptions = computed(() => enumOptions('protocol', PROTOCOLS))
const connMode = ref<'existing' | 'new'>('existing')
const connOptions = computed(() => [
  { value: 'existing', label: t('auditors.conn.existing') },
  { value: 'new', label: t('auditors.conn.new') }
])
const conn = reactive({ name: '', base_url: '', api_key: '', model: '', protocol: 'openai_chat' as Protocol, timeout_ms: null as number | null, proxy: '' })
const channelType = computed(() => CHANNEL_TYPE[form.type])
const resetConn = () => Object.assign(conn, { name: '', base_url: '', api_key: '', model: '', protocol: 'openai_chat', timeout_ms: null, proxy: '' })
const selectedChannel = computed(() => catalog.channel(Number(form.channel_id)) ?? null)
const channelEditOpen = ref(false)
const testingConn = ref(false)

/** Creates the inline connection; its id becomes the auditor's channel (a failed auditor save then keeps it picked). */
async function createChannel(): Promise<number> {
  const body = channelBody({
    type: channelType.value,
    protocol: conn.protocol,
    name: conn.name.trim() || form.name.trim(),
    base_url: conn.base_url.trim(),
    model: conn.model.trim(),
    timeout_ms: Number(conn.timeout_ms) || 0,
    enabled: true
  })
  if (conn.api_key.trim()) body.api_key = conn.api_key.trim()
  if (conn.proxy.trim()) body.proxy = conn.proxy.trim()
  const c = await saveChannel(null, body)
  await catalog.refresh(['channels'])
  form.channel_id = c.id
  connMode.value = 'existing'
  resetConn()
  return c.id
}

async function testConn() {
  const c = selectedChannel.value
  if (!c) return
  testingConn.value = true
  try {
    const r = await testChannel(c.id)
    const url = r.url ? ` · ${r.url}` : ''
    if (r.ok) {
      const msg = t('channels.testOk', { ms: r.latency_ms, model: r.model || c.model })
      host.toast((r.cost !== undefined ? t('channels.testCost', { msg, cost: callCostText(r.cost).text }) : msg) + url, 'success')
    } else host.toast(t('channels.testFailed', { err: [enumLabel('err', r.error), r.status, r.message].filter(Boolean).join(' ') }) + url, 'error')
  } catch (e) {
    toastError(e)
  } finally {
    testingConn.value = false
  }
}

/** The defaults were restored since the form was filled: saving is what applies them. */
const restored = ref(false)
const defaultsOpen = ref(false)

function fill(a: Auditor | null) {
  Object.assign(form, auditorFormOf(a, props.defaults))
  form.channel_id ||= firstChannel()
  restored.value = false
  resetConn()
  connMode.value = form.channel_id ? 'existing' : 'new'
}
const snapshot = () => JSON.stringify(form)
/** The form as filled from a stored auditor: unchanged since, the fresh copy may replace it. */
let shown = ''
// The defaults may arrive after the form opened: show them where it has
// nothing; that is no edit (the fresh copy of the auditor may still replace the form).
watch(
  () => props.defaults,
  (d) => {
    const clean = snapshot() === shown
    fillDefaults(form, d)
    if (clean) shown = snapshot()
  }
)

watch(open, async (v) => {
  if (!v) return
  const a = props.auditor
  clearErrors(errs)
  fill(a)
  if (!a) return
  shown = snapshot()
  const fresh = await fetchAuditor(a.id).catch(() => null)
  if (fresh && open.value && props.auditor?.id === a.id && snapshot() === shown) fill(fresh)
})

const isVerdict = computed(() => form.type === 'llm_verdict')
const onDefault = computed(() => usesDefault(form, props.defaults))
/** Whether the type's default parts are all in use, edited from the default, or the auditor's own. */
const defaultState = computed(() => {
  const parts = isVerdict.value ? (['system_prompt', 'categories'] as const) : (['questions'] as const)
  if (parts.every((k) => onDefault.value[k])) return 'default'
  return parts.some((k) => form.own[k]) ? 'own' : 'edited'
})
const defaultsKind = computed(() => (isVerdict.value ? 'llm' : 'questions'))
/** Without the defaults (not loaded, or failed) the parts that follow them show nothing to edit from: they are locked. */
const locked = computed(() => {
  const off = !props.defaults
  return { questions: off && !form.own.questions, system_prompt: off && !form.own.system_prompt, categories: off && !form.own.categories }
})
const defaultsMissing = computed(() => (isVerdict.value ? locked.value.system_prompt || locked.value.categories : hasQuestions.value && locked.value.questions))

async function restore() {
  const v = props.defaults?.default_version || ''
  if (!(await host.confirm({ message: t(`auditors.restoreConfirm.${defaultsKind.value}`, { v }), confirmText: t('auditors.restoreDefault') }))) return
  restoreDefaults(form, props.defaults)
  restored.value = true
  defaultsOpen.value = false
}

/** The OpenAI overrides of the form (a cleared input is not an override), for the preset shown. */
const formThresholds = computed(() => thresholdOverrides(form.thresholds))
const presetOptions = computed(() => enumOptions('auditors.preset', THRESHOLD_PRESETS.map((p) => p.id)))
const formPreset = computed(() => (props.defaults ? thresholdPresetOf(props.defaults, formThresholds.value) : null))
function applyPreset(id: unknown) {
  const p = THRESHOLD_PRESETS.find((x) => x.id === id)
  if (!p || !props.defaults) return
  form.thresholds = Object.fromEntries(Object.entries(presetThresholds(props.defaults, p.factor)).map(([k, v]) => [k, String(v)]))
}

const config = () => auditorConfig(form, props.defaults)
const draft = (): AuditorDraft => ({ name: form.name, type: form.type, channel_id: Number(form.channel_id), config: config() })
const hasQuestions = computed(() => typeHasQuestions(form.type))

const title = computed(() => {
  const a = props.auditor
  if (!a) return t('auditors.add')
  return t(props.readonly ? 'auditors.viewTitle' : 'auditors.editTitle', { name: a.name })
})

async function save() {
  if (props.readonly) return
  clearErrors(errs)
  if (connMode.value === 'new' && !conn.base_url.trim()) {
    errs.base_url = t('auditors.conn.urlRequired')
    return
  }
  saving.value = true
  try {
    if (connMode.value === 'new') await createChannel()
    await saveAuditor(props.auditor?.id ?? null, draft())
    host.toast(t('saved'), 'success')
    open.value = false
    emit('saved')
  } catch (e) {
    applyErrorsOrToast(errs, e)
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <SFormModal v-model:open="open" :title="title" width="2xl" :loading="saving" @submit="save">
    <div class="mod-form">
      <fieldset class="mod-fieldset" :disabled="readonly">
        <div class="mod-form-row">
          <SField :label="t('auditors.col.name')" required :error="errs.name">
            <SInput v-model="form.name" :maxlength="64" />
          </SField>
          <SField :label="t('auditors.col.type')" :error="errs.type" :hint="auditor ? '' : t('auditors.typeRetiredHint')">
            <SSelect v-model="form.type" :options="typeOptions" :disabled="!!auditor" @update:model-value="(form.channel_id = firstChannel()), (connMode = form.channel_id ? 'existing' : 'new')" />
          </SField>
        </div>
        <SField :label="t('auditors.col.channel')" required :error="errs.channel_id" :hint="t('auditors.conn.hint')">
          <div class="mod-form">
            <SSegmented v-if="!readonly" v-model="connMode" :options="connOptions" size="sm" />
            <div v-if="connMode === 'existing'" class="mod-inline mod-gap mod-wrap">
              <SSelect v-model="form.channel_id" :options="channelOptions" class="mod-grow" />
              <template v-if="selectedChannel">
                <SBadge v-if="selectedChannel.model" tone="gray" size="xs">{{ selectedChannel.model }}</SBadge>
                <SButton v-if="!readonly" size="sm" variant="ghost" :loading="testingConn" @click="testConn">{{ t('channels.test') }}</SButton>
                <SButton size="sm" variant="ghost" @click="channelEditOpen = true">{{ readonly ? t('view') : t('auditors.conn.edit') }}</SButton>
              </template>
              <SHint v-if="!channelOptions.length" inline size="xs">{{ t('auditors.noChannelOfType') }}</SHint>
            </div>
            <div v-else class="mod-form-row" data-testid="mod-auditor-new-channel">
              <SField v-if="channelType === 'llm'" :label="t('channels.protocol')" size="sm">
                <SSelect v-model="conn.protocol" :options="protocolOptions" />
              </SField>
              <SField :label="t('channels.col.baseUrl')" required size="sm" :error="errs.base_url">
                <SInput v-model="conn.base_url" placeholder="https://api.openai.com" />
              </SField>
              <SField :label="t('channels.apiKey')" size="sm" :error="errs.api_key">
                <SInput v-model="conn.api_key" type="password" autocomplete="off" />
              </SField>
              <SField :label="t('channels.col.model')" size="sm" :required="channelType === 'llm'" :error="errs.model">
                <SInput v-model="conn.model" :placeholder="DEFAULT_MODEL[channelType] || 'gpt-4o-mini'" />
              </SField>
              <SField :label="t('channels.col.timeout')" size="sm" :error="errs.timeout_ms">
                <SInput v-model="conn.timeout_ms" type="number" min="500" max="60000" step="100" :placeholder="String(DEFAULT_CHANNEL_TIMEOUT_MS[channelType])" />
              </SField>
              <SField :label="t('channels.col.name')" size="sm" :hint="t('auditors.conn.nameHint')">
                <SInput v-model="conn.name" :maxlength="64" :placeholder="form.name" />
              </SField>
              <SField :label="t('channels.proxy')" size="sm" :error="errs.proxy">
                <SInput v-model="conn.proxy" autocomplete="off" placeholder="socks5://user:pass@host:1080" />
              </SField>
            </div>
          </div>
        </SField>
        <SAlert v-if="errs.config" tone="danger" dense>{{ errs.config }}</SAlert>
      </fieldset>

      <!-- outside the read-only fieldset: a read user may view the defaults -->
      <div v-if="form.type !== 'openai_moderation'" class="mod-default-bar">
        <SBadge :tone="defaultState === 'default' ? 'info' : defaultState === 'own' ? 'purple' : 'warning'" size="sm">
          {{ t(`auditors.defaultState.${defaultState === 'default' && isVerdict ? 'defaultLLM' : defaultState}`, { v: defaults?.default_version || '' }) }}
        </SBadge>
        <span class="mod-ml-auto mod-inline mod-gap">
          <SButton size="sm" variant="ghost" icon="eye" :disabled="!defaults" @click="defaultsOpen = true">{{ t(`auditors.viewDefault.${defaultsKind}`) }}</SButton>
          <SButton size="sm" variant="ghost" icon="refresh" :disabled="readonly || !defaults || defaultState === 'default'" @click="restore">{{ t('auditors.restoreDefault') }}</SButton>
        </span>
      </div>
      <SAlert v-if="restored" tone="info" dense>{{ t('auditors.restored') }}</SAlert>
      <SAlert v-if="defaultsMissing" tone="warning" dense>{{ t('auditors.defaultsUnavailable') }}</SAlert>

      <fieldset class="mod-fieldset" :disabled="readonly">

        <template v-if="form.type === 'openai_moderation'">
          <div class="mod-inline mod-gap">
            <SSegmented :model-value="formPreset ?? ''" :options="presetOptions" size="sm" @update:model-value="applyPreset" />
            <SBadge v-if="!formPreset" tone="info" size="xs">{{ t('auditors.preset.custom') }}</SBadge>
          </div>
          <SHint size="xs">{{ t('auditors.thresholdsHint') }}</SHint>
          <div class="mod-threshold-grid">
            <SField v-for="c in defaults?.openai_categories || []" :key="c" :label="categoryLabel(c)" size="sm">
              <SInput v-model="form.thresholds[c]" type="number" min="0.01" max="1" step="0.01" size="sm" :placeholder="String(defaults?.openai_thresholds[c] ?? '')" />
            </SField>
          </div>
        </template>

        <template v-else-if="hasQuestions">
          <SHint v-if="form.type === 'llm_questions'" size="xs">{{ t('auditors.llmQuestionsHint') }}</SHint>
          <SField :label="t(form.type === 'typesafe' ? 'auditors.reviewImages' : 'auditors.modelImages')" :hint="t(form.type === 'typesafe' ? 'auditors.reviewImagesHint' : 'auditors.modelImagesHint')">
            <SSwitch v-model="form.review_images" />
          </SField>
          <SHint size="xs">{{ t('auditors.questionsHint') }}</SHint>
          <fieldset class="mod-fieldset" :disabled="locked.questions">
            <JevQuestionsEditor v-model="form.questions" :hide-threshold="form.type === 'llm_questions'" />
          </fieldset>
          <SHint v-if="auditor?.rules_version" size="xs">{{ t('auditors.rulesVersion', { v: auditor.rules_version }) }}</SHint>
        </template>

        <template v-else>
          <SField :label="t('auditors.systemPrompt')" :hint="t('auditors.systemPromptHint')">
            <STextarea v-model="form.system_prompt" :rows="10" :disabled="locked.system_prompt" />
          </SField>
          <SField :label="t('auditors.categories')" :hint="t('auditors.categoriesHint')">
            <STextarea v-model="form.categories" :rows="8" :disabled="locked.categories" />
          </SField>
          <div class="mod-form-row">
            <SField :label="t('auditors.toolChoice')">
              <SSelect v-model="form.tool_choice" :options="toolChoiceOptions" />
            </SField>
            <SField :label="t('auditors.maxTurns')"><SInput v-model="form.max_turns" type="number" min="1" max="5" /></SField>
            <SField :label="t('auditors.temperature')"><SInput v-model="form.temperature" type="number" min="0" max="2" step="0.1" /></SField>
            <SField :label="t('auditors.maxTokens')"><SInput v-model="form.max_tokens" type="number" min="64" max="4096" /></SField>
          </div>
          <SField :label="t('auditors.flagAsHitLabel')" :hint="t('auditors.flagAsHitHint')">
            <SSwitch v-model="form.flag_as_hit" />
          </SField>
          <SField :label="t('auditors.modelImages')" :hint="t('auditors.modelImagesHint')">
            <SSwitch v-model="form.review_images" />
          </SField>
        </template>
      </fieldset>
    </div>
    <ChannelEditModal v-model:open="channelEditOpen" :channel="selectedChannel" :readonly="readonly" @saved="catalog.refresh(['channels', 'auditors'])" />
    <AuditorDefaultsDrawer v-model:open="defaultsOpen" :form="form" :defaults="defaults" :readonly="readonly || defaultState === 'default'" @restore="restore" />
    <template v-if="readonly" #footer>
      <SButton @click="open = false">{{ host.i18n.t('ui.close') }}</SButton>
    </template>
    <template v-else #footer-start>
      <SButton icon="play" :disabled="!form.channel_id || connMode === 'new'" @click="emit('try', { id: auditor?.id ?? null, name: form.name || t('auditors.unsaved'), type: form.type, draft: draft() })">{{ t('auditors.tryDraft') }}</SButton>
    </template>
  </SFormModal>
</template>
