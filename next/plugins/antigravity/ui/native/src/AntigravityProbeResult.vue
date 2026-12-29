<script setup lang="ts">
// What a recovery probe (POST /issue/probe) found, for the account tab and the recovery modal.
import { computed } from 'vue'
import { SAlert } from '@sub2api/ui'
import { localizeMessage, useAntigravityHost, type IssueProbeResponse } from './host'

const props = defineProps<{ response: IssueProbeResponse; dense?: boolean }>()
const { t } = useAntigravityHost()

const params = computed(() => ({
  model: props.response.probe.response_model || props.response.probe.model || 'gemini-2.5-flash',
  ms: props.response.probe.latency_ms ?? 0
}))
const failedText = computed(() => {
  const raw = props.response.message || props.response.probe.message
  return raw ? localizeMessage(raw) : t('actionFailed')
})
</script>

<template>
  <div>
    <SAlert
      v-if="response.restored"
      tone="success"
      :dense="dense"
      :title="t('issueModal.restoredTitle')"
      data-testid="antigravity-issue-restored"
    >
      {{ t('issueModal.restoredDetail', params) }}
    </SAlert>
    <SAlert
      v-else-if="response.probe.ok && response.status === 'disabled'"
      tone="info"
      :dense="dense"
      :title="t('issueModal.manualDisabledTitle')"
      data-testid="antigravity-issue-manual-disabled"
    >
      {{ t('issueModal.manualDisabledDetail') }}
    </SAlert>
    <SAlert
      v-else-if="response.probe.ok"
      tone="success"
      :dense="dense"
      :title="t('issueModal.probeOkTitle')"
      data-testid="antigravity-issue-probe-ok"
    >
      {{ t('issueModal.probeOkDetail', params) }}
    </SAlert>
    <SAlert
      v-else
      tone="warning"
      :dense="dense"
      :title="t('issueModal.probeFailedTitle')"
      data-testid="antigravity-issue-probe-failed"
    >
      <span class="antigravity-break">{{ failedText }}</span>
    </SAlert>
  </div>
</template>
