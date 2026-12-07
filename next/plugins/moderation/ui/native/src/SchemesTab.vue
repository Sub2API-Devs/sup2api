<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { SHint } from '@sub2api/ui'
import FlowEditor from './FlowEditor.vue'
import FlowList from './FlowList.vue'
import MasterSwitch from './MasterSwitch.vue'
import SchemeTable from './SchemeTable.vue'
import { useCatalog } from './catalog'
import { useModHost } from './host'
import type { SectionKey } from './nav'

// Schemes (审核方案, 0.16.0): the former flows, bindings and execution
// policy pages in one. A scheme is a binding: scope (default / group /
// account) → flow → how it moderates (post: in the background, pre: first,
// a hit refused) → the similarity block (off / shadow / enforce), with the
// sample rate of post. The master switch is at the top; the flows the
// schemes use are listed below the schemes and edited full width
// (?flow=<id> or ?flow=new), saved = in effect.
const emit = defineEmits<{ (e: 'go-tab', tab: SectionKey): void; (e: 'test-flow', id: number): void }>()
const host = useModHost()
const t = host.t
const catalog = useCatalog()

const table = ref<{ reload(): unknown } | null>(null)
defineExpose({ reload: () => Promise.all([catalog.refresh(), table.value?.reload()]) })
const refreshFlows = () => catalog.refresh(['flows', 'bindings'])
const groupLabel = (id: number) => (id === 0 ? t('flows.defaultGroup') : catalog.groupName(id))

// ---- editor (?flow=<id> | ?flow=new)
const route = host.router.currentRoute
const editor = ref<{ id: number | null; key: number } | null>(null)
let editorKey = 0

/** undefined = no editor, null = a new flow */
function parseFlow(v: unknown): number | null | undefined {
  if (v === 'new') return null
  const n = typeof v === 'string' ? Number(v) : NaN
  return Number.isSafeInteger(n) && n > 0 ? n : undefined
}

watch(
  () => route.value.query.flow,
  (v) => {
    const want = parseFlow(v)
    if (want === undefined) editor.value = null
    else if (!editor.value || editor.value.id !== want) editor.value = { id: want, key: ++editorKey }
  },
  { immediate: true }
)

function openEditor(id: number | null) {
  host.router.push({ query: { ...route.value.query, flow: id === null ? 'new' : String(id) } })
}

function closeEditor() {
  editor.value = null
  const { flow: _drop, ...query } = route.value.query
  host.router.replace({ query })
  void refreshFlows()
}

function onCreated(id: number) {
  if (editor.value) editor.value = { ...editor.value, id }
  host.router.replace({ query: { ...route.value.query, flow: String(id) } })
}

const editing = computed(() => !!editor.value)
</script>

<template>
  <div>
    <FlowEditor
      v-if="editor"
      :key="editor.key"
      :flow-id="editor.id"
      :group-label="groupLabel"
      @close="closeEditor"
      @created="onCreated"
      @changed="refreshFlows"
      @manage="emit('go-tab', 'auditors')"
      @test="emit('test-flow', $event)"
    />
    <template v-if="!editing">
      <MasterSwitch @go-tab="emit('go-tab', $event)" />
      <SHint class="mod-hint">{{ t('schemes.hint') }}</SHint>
      <SchemeTable ref="table" @open-flow="openEditor" />
      <FlowList @open="openEditor" />
    </template>
  </div>
</template>
