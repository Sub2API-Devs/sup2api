<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { isApiError } from '@sub2api/host'
import { SAlert, SButton, SCard, SEmpty, SField, SGrid, SHint, SSelect, STextarea } from '@sub2api/ui'
import TestResultView from './TestResultView.vue'
import TraceView from './TraceView.vue'
import ImageInput from './ImageInput.vue'
import { sortBindings } from './bindingOps'
import { useCatalog } from './catalog'
import { fetchFlowVersions, runTest, useModHost, type TestTarget } from './host'
import { useAsync } from './useAsync'
import type { Binding } from './types'
import type { SectionKey } from './nav'

const props = defineProps<{ preset?: { flow_id: number; n: number } | null }>()
const emit = defineEmits<{ (e: 'go-tab', tab: SectionKey): void }>()

// Playground (0.16.0, the flow simulation taken in): POST /test runs a text
// (and images) by a scheme - the flow a request of that scope would go by,
// pre or post as the scheme says - or by one flow, its version in effect or
// an older one. Nothing is cached, recorded or counted. Only the latest run
// shows. The flow editor's "run in the playground" picks its flow (preset).
const host = useModHost()
const t = host.t
const catalog = useCatalog()

/** The picked target: "s:<group>:<account>" a scheme, "f:<flow id>" a flow. */
const target = ref('s:0:0')
const version = ref(0)
const text = ref('')
const images = ref<string[]>([])
const required = ref(false)

const groupLabel = (id: number) => (id === 0 ? t('flows.defaultGroup') : catalog.groupName(id))
function schemeLabel(b: Binding): string {
  const scope = b.account_id
    ? b.group_id
      ? t('bindings.accountInGroup', { account: `#${b.account_id}`, group: groupLabel(b.group_id) })
      : t('bindings.accountAnyGroup', { account: `#${b.account_id}` })
    : groupLabel(b.group_id)
  return `${scope} → ${catalog.flowName(b.flow_id)} · ${t(`schemes.mode.${b.mode ?? 'post'}`)}`
}
const targetOptions = computed(() => {
  const schemes = sortBindings(catalog.state.bindings).filter((b) => b.flow_id > 0)
  const hasDefault = schemes.some((b) => !b.group_id && !b.account_id)
  return [
    {
      value: null,
      label: t('test.bySchemes'),
      options: [
        ...(hasDefault ? [] : [{ value: 's:0:0', label: t('test.defaultScheme') }]),
        ...schemes.map((b) => ({ value: `s:${b.group_id}:${b.account_id}`, label: schemeLabel(b) }))
      ]
    },
    {
      value: null,
      label: t('test.byFlow'),
      options: catalog.state.flows.map((f) => ({ value: `f:${f.id}`, label: `${f.name} #${f.id}` + (f.version ? ` v${f.version}` : ` · ${t('flows.notInEffect')}`) }))
    }
  ]
})
const flowId = computed(() => (target.value.startsWith('f:') ? Number(target.value.slice(2)) : 0))
const versions = useAsync(() => fetchFlowVersions(flowId.value), () => t('flows.loadFailed'))
watch(flowId, (id) => {
  version.value = 0
  versions.data.value = null
  if (id) void versions.reload()
})
const versionOptions = computed(() => [
  { value: 0, label: t('test.currentVersion') },
  ...(versions.data.value?.items ?? []).filter((v) => !v.current).map((v) => ({ value: v.version, label: `v${v.version}` }))
])

watch(
  () => props.preset,
  (p) => {
    if (p) target.value = `f:${p.flow_id}`
  },
  { immediate: true }
)

function testTarget(): TestTarget {
  if (flowId.value) return { flow_id: flowId.value, ...(version.value ? { version: version.value } : {}) }
  const [, g, a] = target.value.split(':')
  return { group_id: Number(g) || 0, account_id: Number(a) || 0 }
}

const test = useAsync(() => runTest(text.value, images.value, testTarget()), () => t('test.failed'))
const result = test.data
const running = test.loading
const notConfigured = computed(() => isApiError(test.failure.value) && test.failure.value.code === 'not_configured')
const failure = computed(() => (required.value ? t('test.required') : notConfigured.value ? '' : test.error.value))
/** The scheme the run went by (a scheme target). */
const matched = computed(() => (result.value?.binding ? schemeLabel(result.value.binding) : ''))

const samples = ['normal', 'suspicious', 'jailbreak'] as const
function useSample(k: (typeof samples)[number]) {
  text.value = t(`test.sample.${k}Text`)
}

function run() {
  required.value = !text.value.trim() && !images.value.length
  test.reset()
  if (!required.value) test.reload()
}

function onKey(e: KeyboardEvent) {
  if (e.key === 'Enter' && (e.ctrlKey || e.metaKey)) run()
}
</script>

<template>
  <div>
    <SHint class="mod-hint">{{ t('test.hint') }}</SHint>

    <SGrid template="repeat(auto-fit, minmax(min(340px, 100%), 1fr))" class="mod-test-grid">
      <SCard :title="t('test.title')">
        <div class="mod-form">
          <SField :label="t('test.target')" :hint="t('test.targetHint')">
            <SSelect v-model="target" :options="targetOptions" searchable />
          </SField>
          <SField v-if="flowId" :label="t('test.version')">
            <SSelect v-model="version" :options="versionOptions" />
          </SField>
          <ImageInput v-model="images">
            <STextarea v-model="text" class="mod-textarea" :rows="8" :placeholder="t('test.placeholder')" :aria-label="t('test.title')" @keydown="onKey" />
          </ImageInput>
        </div>
        <template #footer>
          <SHint inline size="xs">{{ t('labelColon', { label: t('test.samples') }) }}</SHint>
          <SButton v-for="s in samples" :key="s" variant="ghost" size="sm" @click="useSample(s)">{{ t(`test.sample.${s}`) }}</SButton>
          <SButton variant="primary" icon="play" class="mod-ml-auto" :loading="running" :disabled="!text.trim() && !images.length" @click="run">
            {{ running ? t('test.running') : t('test.run') }}
          </SButton>
        </template>
      </SCard>

      <SCard :title="t('test.result')">
        <SAlert v-if="notConfigured" tone="warning">
          {{ t('test.notConfigured') }}
          <template #actions>
            <SButton variant="primary" size="sm" @click="emit('go-tab', 'schemes')">{{ t('nav.items.schemes') }}</SButton>
          </template>
        </SAlert>
        <SAlert v-else-if="failure" tone="danger">{{ failure }}</SAlert>
        <SEmpty v-else-if="!result" :text="running ? t('test.running') : t('test.empty')" icon="eyeglass" />
        <template v-else>
          <SHint v-if="matched" size="xs" class="mod-block">{{ t('test.matched', { scheme: matched }) }}</SHint>
          <TestResultView :result="result" />
        </template>
      </SCard>
    </SGrid>

    <SCard v-if="result" :title="t('detail.trace')" class="mod-section">
      <TraceView :trace="result.trace" />
    </SCard>
  </div>
</template>
