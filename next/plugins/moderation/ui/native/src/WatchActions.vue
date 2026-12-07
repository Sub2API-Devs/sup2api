<script setup lang="ts">
import { ref } from 'vue'
import { SButton } from '@sub2api/ui'
import { useModHost } from './host'
import type { Watch } from './types'
import WatchActionDialog from './WatchActionDialog.vue'
import type { WatchAction } from './watchLevels'

// Inline watch list actions of one user in the user drawer: add or remove,
// each confirmed in WatchActionDialog. Emits the new entry (null = removed).
defineProps<{ userId: number; watch: Watch | null; size?: 'sm' | 'md' }>()
const emit = defineEmits<{ (e: 'changed', w: Watch | null): void }>()
const t = useModHost().t

const pending = ref<WatchAction | null>(null)
</script>

<template>
  <span class="mod-watch-actions">
    <SButton v-if="watch" :size="size || 'sm'" variant="ghost" @click="pending = { kind: 'release' }">{{ t('watch.remove') }}</SButton>
    <SButton v-else :size="size || 'sm'" @click="pending = { kind: 'add' }">{{ t('watchActions.add.observe') }}</SButton>
    <WatchActionDialog v-model:action="pending" :user-id="userId" @changed="emit('changed', $event)" />
  </span>
</template>
