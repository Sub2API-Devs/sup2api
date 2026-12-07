<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, reactive, ref } from 'vue'
import { isApiError } from '@sub2api/host'
import { SAlert, SBadge, SButton, SCard, SLink, SSpinner } from '@sub2api/ui'
import FlowCanvas from './FlowCanvas.vue'
import FlowConfigCard from './FlowConfigCard.vue'
import FlowVersions from './FlowVersions.vue'
import { useCatalog } from './catalog'
import { dt, joinList } from './format'
import { canManage, errorMessage, fetchFlow, saveFlow, setFlowEnabled, setFlowScope, toastError, useModHost } from './host'
import type { Flow, Scope, Spec } from './types'
import { applyTemplate, auditorIndex, autoTimeoutMs, canonicalSpec, canvasAuditors, flowBody, isAuditorType, legacyOf, newSpec, NEW_FLOW_SCOPE, sameSpec } from './flowOps'
import { validateSpec, type SpecIssue } from './flowValidate'

// Flow editor of the schemes page (0.16.0: saved = in effect). Name + spec
// are kept locally and compared with the flow as saved ("unsaved"); saving
// puts a changed spec in effect at once as a new version (PUT /flows/:id
// with expected_version: another save meanwhile is a 409). Older versions
// are listed with a rollback (FlowVersions). A version saved before 0.16.0
// may hold settings a save no longer takes (Flow.legacy: all / at_least,
// fallback stages): it keeps running as stored and the editor says what to
// change before it can be saved. The enabled switch and the scope are
// columns of the flow, not of the spec: a change saves at once (before the
// first save it goes with the new flow).
const props = defineProps<{ flowId: number | null; groupLabel: (id: number) => string }>()
const emit = defineEmits<{
  (e: 'close'): void
  /** a new flow was saved for the first time */
  (e: 'created', id: number): void
  /** the flow changed on the server (the list reloads) */
  (e: 'changed'): void
  (e: 'manage'): void
  /** run the saved flow in the playground */
  (e: 'test', id: number): void
}>()
const host = useModHost()
const t = host.t
const manage = computed(() => canManage())

const loading = ref(true)
const loadError = ref('')
const saved = ref<Flow | null>(null)
const name = ref('')
const spec = ref<Spec>(newSpec())
/** The fields that apply at once. */
const live = reactive<{ enabled: boolean; scope: Scope | null }>({ enabled: true, scope: NEW_FLOW_SCOPE })
type LiveField = keyof typeof live
const busy = ref<'save' | LiveField | null>(null)
const versionsOpen = ref(false)

// Auditors and channels of the library come from the shared catalog.
const catalog = useCatalog()
const auditors = computed(() => canvasAuditors(catalog.state.auditors, catalog.state.channels))
const lookup = computed(() => auditorIndex(auditors.value))

const savedSpec = (f: Flow) => canonicalSpec(f.spec ?? newSpec())

function resetFrom(f: Flow) {
  saved.value = f
  name.value = f.name
  spec.value = savedSpec(f)
  Object.assign(live, { enabled: f.enabled, scope: f.scope })
}

async function load() {
  loading.value = true
  loadError.value = ''
  try {
    const id = saved.value?.id ?? props.flowId
    const [f] = await Promise.all([id ? fetchFlow(id) : Promise.resolve(null), catalog.ensure()])
    if (f) resetFrom(f)
    else {
      // A new flow starts from the recommended "first → review" template.
      spec.value = applyTemplate(
        newSpec(),
        'first_review',
        auditors.value.filter((a) => isAuditorType(a.type))
      )
    }
  } catch (e) {
    loadError.value = errorMessage(e, t('flows.loadFailed'))
  } finally {
    loading.value = false
  }
}

/** Reloads the saved flow after a rollback. */
async function refresh() {
  if (!saved.value) return
  try {
    resetFrom(await fetchFlow(saved.value.id))
  } catch (e) {
    toastError(e, 'flows.loadFailed')
  }
  emit('changed')
}

const isNew = computed(() => !saved.value)
const issues = computed(() => validateSpec(spec.value, lookup.value.typeOf))
const nameMissing = computed(() => !name.value.trim())
const dirty = computed(() => !saved.value || name.value !== saved.value.name || !sameSpec(spec.value, savedSpec(saved.value)))
const version = computed(() => saved.value?.version ?? 0)
/** The old settings of the version in effect (the backend's list, else read from the spec). */
const legacy = computed(() => {
  const list = saved.value?.legacy?.length ? saved.value.legacy : legacyOf(saved.value?.spec)
  return list.map((k) => t(`flows.legacy.${k}`))
})
const autoMs = computed(() => autoTimeoutMs(spec.value, lookup.value.byId))
const groupNames = computed(() => (saved.value?.groups || []).map(props.groupLabel))
const accountBindings = computed(() => saved.value?.accounts?.length ?? 0)
const schemeCount = computed(() => (saved.value ? catalog.state.bindings.filter((b) => b.flow_id === saved.value!.id).length : 0))

function issueText(i: SpecIssue): string {
  const prefix = i.stage === undefined ? '' : t('flows.stagePrefix', { n: i.stage + 1 })
  const suffix = i.field ? ` (${i.field})` : i.auditor !== undefined && i.code === 'unknown_auditor' ? ` (#${i.auditor})` : ''
  return prefix + t(`flows.issue.${i.code}`) + suffix
}

function fail(e: unknown) {
  const fields = isApiError(e) ? Object.values(e.fields) : []
  if (isApiError(e) && (e.status === 409 || e.code === 'version_conflict')) host.toast(t('flows.saveConflict'), 'error')
  else if (isApiError(e) && e.fieldCodes.scope === 'invalid_scope') host.toast(t('flows.invalidScope'), 'error')
  else if (fields.length) host.toast(joinList(fields, 'clauseSep'), 'error')
  else toastError(e)
}

/**
 * Saves name + spec (creates a new flow). A new flow counts as saved right
 * after the POST, so a failed enable afterwards never makes the next save
 * create it again.
 */
async function save() {
  busy.value = 'save'
  const before = version.value
  try {
    const body = flowBody(name.value.trim(), spec.value, live.scope)
    const creating = !saved.value
    const f = await saveFlow(saved.value?.id ?? null, { ...body, expected_version: before })
    resetFrom(f)
    if (creating) emit('created', f.id)
    emit('changed')
    host.toast(f.version > before ? t('flows.savedV', { v: f.version }) : t('saved'), 'success')
    if (creating && f.enabled !== live.enabled) await applyInitialEnabled(f)
  } catch (e) {
    fail(e)
  } finally {
    busy.value = null
  }
}

/** The enabled switch chosen before the first save, applied to the new flow. */
async function applyInitialEnabled(f: Flow) {
  try {
    await setFlowEnabled(f.id, live.enabled)
    saved.value = { ...saved.value!, enabled: live.enabled }
    emit('changed')
  } catch (e) {
    live.enabled = f.enabled
    fail(e)
  }
}

/** Saves a field that applies at once; before the first save it is only kept (persist sends it). */
async function saveLive<K extends LiveField>(field: K, v: (typeof live)[K], call: (f: Flow) => Promise<unknown>) {
  const f = saved.value
  if (!f) {
    live[field] = v
    return
  }
  busy.value = field
  try {
    await call(f)
    live[field] = v
    saved.value = { ...f, [field]: v }
    host.toast(t(`flows.${field}Saved`), 'success')
    emit('changed')
  } catch (e) {
    fail(e)
  } finally {
    busy.value = null
  }
}
const setEnabled = (v: boolean) => saveLive('enabled', v, (f) => setFlowEnabled(f.id, v))
const setScope = (v: Scope) => saveLive('scope', v, (f) => setFlowScope(f.id, v))

function openTest() {
  if (dirty.value) host.toast(t('flows.testUnsaved'), 'warning')
  emit('test', saved.value!.id)
}

// ---- leaving with unsaved changes

/** Route changes and page unloads ask first (new-api FormNavigationGuard). */
const guarded = computed(() => manage.value && dirty.value && !isNew.value)
let allowLeave = false

const confirmLeave = () =>
  host.confirm({ title: t('flows.leaveTitle'), message: t('flows.leaveMessage'), confirmText: t('flows.leave'), cancelText: t('flows.stay'), danger: true })

async function requestClose() {
  // the back button also asks for a new flow that already has a name
  const ask = guarded.value || (manage.value && isNew.value && !nameMissing.value)
  if (ask && !(await confirmLeave())) return
  allowLeave = true
  emit('close')
}

function onBeforeUnload(e: BeforeUnloadEvent) {
  if (!guarded.value) return
  e.preventDefault()
  e.returnValue = ''
}

const offGuard = host.router.beforeEach((to, from) => {
  if (allowLeave || !guarded.value) return true
  if (to.path === from.path && to.query.flow === from.query.flow) return true
  // ?flow=new → ?flow=<id> after the first save
  if (to.path === from.path && from.query.flow === 'new' && to.query.flow === String(saved.value?.id)) return true
  return confirmLeave()
})

onMounted(() => {
  window.addEventListener('beforeunload', onBeforeUnload)
  load()
})
onBeforeUnmount(() => {
  window.removeEventListener('beforeunload', onBeforeUnload)
  offGuard()
})
</script>

<template>
  <div class="mod-editor">
    <SLink as="button" class="mod-editor-back" @click="requestClose">← {{ t('flows.back') }}</SLink>
    <div class="mod-editor-title">
      <h2>{{ saved ? saved.name : t('flows.newTitle') }}</h2>
      <SBadge v-if="saved" tone="gray" class="mod-num">#{{ saved.id }}</SBadge>
      <SBadge v-if="version" tone="info" :title="saved?.saved_at ? t('flows.savedAt', { time: dt(saved.saved_at) }) : undefined">v{{ version }}</SBadge>
      <SBadge v-else-if="saved" tone="warning" :title="t('flows.notInEffectHint')">{{ t('flows.notInEffect') }}</SBadge>
      <SBadge v-if="!loading && manage && dirty && !isNew" tone="warning">{{ t('flows.badgeChanges') }}</SBadge>
      <SBadge v-if="saved" tone="gray">{{ t('flows.usedBySchemes', { n: schemeCount }) }}</SBadge>
    </div>

    <SSpinner v-if="loading" block />
    <SAlert v-else-if="loadError" tone="danger">
      {{ loadError }}
      <SButton size="sm" class="mod-ml" @click="load">{{ t('retry') }}</SButton>
    </SAlert>
    <template v-else>
      <SAlert v-if="legacy.length" tone="warning" class="mod-block" data-testid="mod-flow-legacy">{{ t('flows.legacyNote', { items: joinList(legacy) }) }}</SAlert>
      <FlowConfigCard
        v-model:name="name"
        v-model:spec="spec"
        :enabled="live.enabled"
        :scope="live.scope"
        :groups="groupNames"
        :accounts="accountBindings"
        :auto-ms="autoMs"
        :is-new="isNew"
        :disabled="!manage"
        :busy="busy"
        @update:enabled="setEnabled"
        @update:scope="setScope"
        @go-list="requestClose"
      />

      <SCard :title="t('flows.stagesTitle')" :subtitle="t('flows.stagesDesc')">
        <FlowCanvas v-model:spec="spec" :auditors="auditors" :disabled="!manage" @manage="emit('manage')" />
        <ul v-if="manage && issues.length" class="mod-issues" role="alert">
          <li v-for="(i, n) in issues" :key="`${n}-${i.code}`">{{ issueText(i) }}</li>
        </ul>
      </SCard>

      <div class="mod-editor-footer">
        <p class="mod-sub mod-mr-auto">{{ t('flows.footerNote') }}</p>
        <SButton v-if="saved && manage" size="sm" icon="play" @click="openTest">{{ t('flows.goTest') }}</SButton>
        <SButton v-if="saved?.version" size="sm" icon="clock" @click="versionsOpen = true">{{ t('flows.versionHistory') }}</SButton>
        <span v-if="manage" :title="nameMissing ? t('flows.nameRequired') : ''">
          <SButton size="sm" variant="primary" :loading="busy === 'save'" :disabled="!!busy || nameMissing || issues.length > 0 || (!dirty && !!version)" @click="save">{{ t('save') }}</SButton>
        </span>
      </div>
    </template>

    <FlowVersions v-model:open="versionsOpen" :flow="saved" @rolled-back="refresh" />
  </div>
</template>
