<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { SBadge, SCard, SHint, SLink, SSwitch } from '@sub2api/ui'
import { canManageSettings, toastError, useModHost } from './host'
import { patchSettings } from './settingsPatch'
import { useStatus } from './status'
import type { SectionKey } from './nav'

// The master switch (setting `enabled`, 0.16.0) at the top of the schemes
// page: off, no scheme applies. Those who may edit the settings switch it
// here (the other settings stay as stored), the others see its state. The
// similarity block's own switch (sim_enabled) is shown beside it.
const emit = defineEmits<{ (e: 'go-tab', tab: SectionKey): void }>()
const host = useModHost()
const t = host.t
const status = useStatus()
const editable = computed(() => canManageSettings())
const enabled = computed(() => status.data.value?.enabled ?? status.data.value?.runtime.enabled ?? false)
const sim = computed(() => !!status.data.value?.sim_enabled)
const busy = ref(false)
onMounted(() => !status.data.value && status.reload())

async function toggle(on: boolean) {
  if (!on && !(await host.confirm({ message: t('schemes.offConfirm'), confirmText: t('disabled'), danger: true }))) return
  busy.value = true
  try {
    await patchSettings({ enabled: on })
    host.toast(t('saved'), 'success')
    await status.reload()
  } catch (e) {
    toastError(e)
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <SCard class="mod-block" data-testid="mod-master-switch">
    <div class="mod-inline mod-gap mod-wrap">
      <strong>{{ t('schemes.master') }}</strong>
      <SSwitch v-if="editable" :model-value="enabled" :disabled="busy || !status.data.value" :aria-label="t('schemes.master')" @update:model-value="toggle" />
      <SBadge :tone="enabled ? 'success' : 'gray'" dot>{{ enabled ? t('mode.on') : t('mode.off') }}</SBadge>
      <SHint inline size="xs">{{ t('schemes.masterHint') }}</SHint>
      <span class="mod-ml-auto mod-inline mod-gap">
        <SBadge :tone="sim ? 'purple' : 'gray'" size="xs" :title="t('schemes.simSwitchHint')">{{ sim ? t('schemes.simOn') : t('schemes.simOff') }}</SBadge>
        <SLink v-if="editable" as="button" @click="emit('go-tab', 'settings')">{{ t('settings') }}</SLink>
      </span>
    </div>
  </SCard>
</template>
