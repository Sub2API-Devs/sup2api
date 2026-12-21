<script setup lang="ts">
import { computed, onErrorCaptured, ref, watch } from 'vue'
import { SModal } from '@sub2api/ui'
import type { Account } from '@/api/types'
import PluginComponent from '@/components/plugin/PluginComponent.vue'
import { lt } from '@/i18n'
import { usePluginStore, type PluginAccountActionEntry } from '@/stores/plugins'

// Mounts a native component declared on `ui.accountActions[].component` (UI
// 4.5) when a single account row triggers the action. Once the plugin module
// is loaded, the plugin's own modal component renders directly (receiving
// `{open, account}` and emitting `update:open` / `changed`); while the module
// is loading, missing, mismatched or crashed, a host SModal wraps
// PluginComponent's spinner / error + Retry box so the user is never left
// without feedback.
const props = defineProps<{ open: boolean; entry: PluginAccountActionEntry | null; account: Account | null }>()
const emit = defineEmits<{ (e: 'update:open', v: boolean): void; (e: 'changed'): void }>()
const plugins = usePluginStore()

const crashed = ref(false)
const comp = computed(() => (props.entry ? plugins.component(props.entry.pluginKey, props.entry.component) : undefined))
const ready = computed(() => !!props.entry && plugins.listed && !plugins.pending[props.entry.pluginKey] && !!comp.value && !crashed.value)
const title = computed(() => {
  const name = props.entry ? lt(props.entry.label) || props.entry.id : ''
  return props.account?.name ? `${name} · ${props.account.name}` : name
})

watch(() => [props.open, props.entry?.pluginKey, props.entry?.component] as const, ([isOpen]) => {
  if (isOpen) crashed.value = false
})

onErrorCaptured((err) => {
  console.error(`[plugins] account action component ${props.entry?.pluginKey}/${props.entry?.component} failed`, err)
  crashed.value = true
  return false
})
</script>

<template>
  <template v-if="entry && account">
    <component :is="comp" v-if="ready" :open="open" :account="account" @update:open="emit('update:open', $event)" @changed="emit('changed')" />
    <SModal v-else :open="open" :title="title" @update:open="emit('update:open', $event)">
      <PluginComponent :plugin-key="entry.pluginKey" :name="entry.component" />
    </SModal>
  </template>
</template>
