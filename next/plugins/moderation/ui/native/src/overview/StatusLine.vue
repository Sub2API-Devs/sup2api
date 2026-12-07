<script setup lang="ts">
import { computed } from 'vue'
import { SAlert, SBadge, SButton, type Tone } from '@sub2api/ui'
import { useCatalog } from '../catalog'
import { canManage, canManageSettings, useModHost } from '../host'
import type { Status } from '../types'
import type { SectionKey } from '../nav'

// Running state (new-api status-line, 0.16.0) as short label + badge
// entries: moderation (the master switch, running or stopped), the schemes
// (bindings with a flow) and how they moderate (pre / post), their
// similarity block (shadow / enforce, and whether its switch is on),
// channels; plus the setup hint when nothing is bound or moderation is off,
// and a hint when schemes do not apply (GET /status schemes.inactive).
const props = defineProps<{ status: Status }>()
const emit = defineEmits<{ (e: 'go-tab', tab: SectionKey): void }>()
const t = useModHost().t
const catalog = useCatalog()

interface Badge {
  text: string
  tone: Tone
  title?: string
  dot?: boolean
}

const state = computed<Badge[]>(() => {
  const run = !props.status.enabled ? { tone: 'gray' as const, key: 'off' } : props.status.running ? { tone: 'success' as const, key: 'running' } : { tone: 'warning' as const, key: 'stopped' }
  return [{ text: t(`statusLine.${run.key}`), tone: run.tone, dot: true, title: t(`statusLine.levelHint.${props.status.enabled ? 'on' : 'off'}`) }]
})

/** The schemes, counted by the plugin (absent on a node before 0.16.0: counted from the bindings). */
const counts = computed(() => {
  if (props.status.schemes) return props.status.schemes
  const live = catalog.state.bindings.filter((b) => b.flow_id > 0)
  return {
    total: live.length,
    pre: live.filter((b) => b.mode === 'pre').length,
    post: live.filter((b) => b.mode !== 'pre').length,
    sim_shadow: live.filter((b) => b.sim_mode === 'shadow').length,
    sim_enforce: live.filter((b) => b.sim_mode === 'enforce').length,
    inactive: live.filter((b) => b.inactive).length
  }
})

const schemes = computed<Badge[]>(() => {
  const c = counts.value
  const list: Badge[] = [{ text: t('statusLine.schemes', { n: c.total }), tone: c.total ? 'gray' : 'warning' }]
  if (c.inactive) list.push({ text: t('statusLine.inactive', { n: c.inactive }), tone: 'danger' })
  return list
})

const modes = computed<Badge[] | null>(() => {
  const c = counts.value
  if (!c.total) return null
  const list: Badge[] = []
  if (c.pre) list.push({ text: t('statusLine.pre', { n: c.pre }), tone: 'danger' })
  if (c.post) list.push({ text: t('statusLine.post', { n: c.post }), tone: 'info' })
  return list
})

const sim = computed<Badge[]>(() => {
  const c = counts.value
  if (!props.status.sim_enabled) return [{ text: t('statusLine.simOff'), tone: 'gray', title: t('statusLine.simOffHint') }]
  return [
    { text: t('statusLine.simShadow', { n: c.sim_shadow }), tone: c.sim_shadow ? 'purple' : 'gray' },
    { text: t('statusLine.simEnforce', { n: c.sim_enforce }), tone: c.sim_enforce ? 'success' : 'gray' }
  ]
})

const channels = computed<Badge[]>(() => {
  const all = catalog.state.channels.length
  const down = catalog.state.channels.filter((c) => !c.enabled).length
  return [down ? { text: t('statusLine.channelsDown', { n: down }), tone: 'warning' } : { text: t('statusLine.channelsOk', { ok: all, n: all }), tone: 'success' }]
})

// The settings link only for those who may edit the settings (canManageSettings).
const settingsLink = computed(() => canManageSettings())
const entries = computed(() =>
  [
    { key: 'state', badges: state.value },
    { key: 'schemes', badges: schemes.value },
    { key: 'modes', badges: modes.value },
    { key: 'sim', badges: sim.value },
    { key: 'channels', badges: channels.value }
  ].filter((e): e is { key: string; badges: Badge[] } => !!e.badges?.length)
)

interface Notice {
  tone: 'warning' | 'info'
  text: string
  /** the section its button opens ('' = none) */
  action: 'schemes' | ''
}

/** The setup hint (not configured, else off), then schemes that do not apply. */
const notices = computed<Notice[]>(() => {
  const list: Notice[] = []
  if (!props.status.runtime.configured) list.push({ tone: 'warning', text: t('overview.notConfigured'), action: canManage() ? 'schemes' : '' })
  else if (!props.status.enabled) list.push({ tone: 'info', text: t('overview.offHint'), action: settingsLink.value ? 'schemes' : '' })
  const stale = props.status.stale_bindings ?? 0
  if (stale > 0) list.push({ tone: 'warning', text: t('overview.staleBindings', { n: stale }), action: 'schemes' })
  return list
})
</script>

<template>
  <dl class="mod-status-line">
    <div v-for="e in entries" :key="e.key" class="mod-status-item">
      <dt>{{ t(`statusLine.label.${e.key}`) }}</dt>
      <dd>
        <SBadge v-for="b in e.badges" :key="b.text" :tone="b.tone" :dot="b.dot" size="xs" :title="b.title">{{ b.text }}</SBadge>
      </dd>
    </div>
  </dl>

  <SAlert v-for="n in notices" :key="n.text" :tone="n.tone" class="mod-block">
    {{ n.text }}
    <template v-if="n.action" #actions>
      <SButton :variant="n.tone === 'warning' ? 'primary' : 'secondary'" size="sm" @click="emit('go-tab', n.action)">{{ t('nav.items.schemes') }}</SButton>
    </template>
  </SAlert>
</template>
