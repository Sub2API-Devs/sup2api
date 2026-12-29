<script setup lang="ts">
// Moves the accounts whose xAI tokens are still stored in Sup2API to Grok Hub.
import { computed, ref } from 'vue'
import { SAlert, SButton, SHint, SSettingRow, SSettingsGroup } from '@sub2api/ui'
import { errorMessage, useGrokBuildHost } from './host'
import { syncLegacyAccounts, type SyncProgress, type SyncResult } from './legacySync'

defineProps<{ disabled: boolean }>()

const { t } = useGrokBuildHost()
const progress = ref<SyncProgress | null>(null)
const result = ref<SyncResult | null>(null)
const failure = ref<unknown>(null)

const progressText = computed(() =>
  progress.value
    ? t(progress.value.phase === 'scan' ? 'sync.scanning' : 'sync.importing', { done: progress.value.done, total: progress.value.total })
    : ''
)

async function onSync() {
  result.value = null
  failure.value = null
  progress.value = { phase: 'scan', done: 0, total: 0 }
  try {
    result.value = await syncLegacyAccounts((p) => (progress.value = p))
  } catch (e) {
    failure.value = e
  } finally {
    progress.value = null
  }
}
</script>

<template>
  <SSettingsGroup :title="t('sync.title')" :description="t('sync.hint')" data-testid="grok-build-sync">
    <SSettingRow stacked :label="t('sync.action')" :description="t('sync.actionHint')">
      <div class="grok-build-stack">
        <div class="grok-build-row">
          <SButton
            type="button"
            size="sm"
            variant="secondary"
            icon="refresh"
            :loading="progress !== null"
            :disabled="disabled || progress !== null"
            data-testid="grok-build-sync-start"
            @click="onSync"
          >
            {{ t('sync.action') }}
          </SButton>
          <SHint v-if="progressText" size="xs" data-testid="grok-build-sync-progress">{{ progressText }}</SHint>
          <SHint v-else-if="disabled" size="xs">{{ t('sync.needHub') }}</SHint>
        </div>
        <SAlert
          v-if="result"
          :tone="result.failures.length ? 'warning' : 'success'"
          dense
          data-testid="grok-build-sync-result"
        >
          {{ t('sync.result', { imported: result.imported, skipped: result.skipped, failed: result.failures.length }) }}
          <ul v-if="result.failures.length" class="grok-build-list grok-build-break">
            <li v-for="f in result.failures" :key="f.id">#{{ f.id }} {{ f.name }}: {{ errorMessage(f.error, t('actionFailed')) }}</li>
          </ul>
        </SAlert>
        <SAlert v-if="failure" tone="danger" dense data-testid="grok-build-sync-error">
          {{ errorMessage(failure, t('actionFailed')) }}
        </SAlert>
      </div>
    </SSettingRow>
  </SSettingsGroup>
</template>
