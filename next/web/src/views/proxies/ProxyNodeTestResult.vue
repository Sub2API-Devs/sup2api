<script setup lang="ts">
// The result of testing a proxy from this gateway node (POST /proxies/:id/test) in the proxies table.
import { useI18n } from 'vue-i18n'
import { SCode, SHint, SIcon } from '@sub2api/ui'
import type { ProxyTestResult } from '@/api/types'

defineProps<{ result: ProxyTestResult }>()
const { t } = useI18n()
</script>

<template>
  <div class="text-xs">
    <SHint v-if="result.ok" inline size="xs" tone="success" class="inline-flex items-center gap-1">
      <SIcon name="check" class="h-3.5 w-3.5" />
      {{ t('proxies.ok') }}
      <span v-if="result.latency_ms !== undefined">· {{ result.latency_ms }} ms</span>
    </SHint>
    <SHint v-else inline size="xs" tone="danger" class="inline-flex items-center gap-1">
      <SIcon name="x" class="h-3.5 w-3.5" />{{ t('proxies.failed') }}
    </SHint>
    <SHint v-if="result.ip" size="xs">{{ t('proxies.exitIp') }}: <SCode inline :text="result.ip" /></SHint>
    <SHint v-if="result.message" size="xs" class="max-w-xs truncate" :title="result.message">{{ result.message }}</SHint>
  </div>
</template>
