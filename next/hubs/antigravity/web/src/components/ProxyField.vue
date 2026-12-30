<script setup lang="ts">
import { onBeforeUnmount, ref, watch } from 'vue'
import { ElMessage } from 'element-plus'
import { testProxy } from '@/api/hub'
import type { ProxyTestResult } from '@/api/types'
import { t } from '@/kit'
import EgressSummary from './EgressSummary.vue'

/** A proxy address with a test of it through agy before anything is saved. */
const props = defineProps<{ placeholder: string; accountId?: number; disabled?: boolean }>()
const proxy = defineModel<string>({ required: true })

const checking = ref(false)
const report = ref<ProxyTestResult | null>(null)
let latestCheck = 0

// A result only describes the address it was made for.
function dropCheck() {
  latestCheck += 1
  checking.value = false
  report.value = null
}
watch(() => [proxy.value, props.disabled], dropCheck)
onBeforeUnmount(dropCheck)

async function runCheck() {
  const url = proxy.value.trim()
  if (!url) {
    ElMessage.warning(t('egress.precheckNeedsProxy'))
    return
  }
  dropCheck()
  const check = latestCheck
  checking.value = true
  try {
    const result = await testProxy(url, props.accountId)
    if (check === latestCheck) report.value = result
  } catch {
    // Handled by apiRequest
  } finally {
    if (check === latestCheck) checking.value = false
  }
}
</script>

<template>
  <div class="agh-proxy">
    <div class="agh-proxy-row">
      <el-input
        v-model="proxy"
        :placeholder="placeholder"
        :disabled="disabled"
        class="cxh-mono"
        clearable
        autocomplete="off"
        data-testid="input-proxy"
      />
      <el-button :loading="checking" :disabled="disabled" data-testid="btn-precheck" @click="runCheck">
        {{ t('egress.precheckBtn') }}
      </el-button>
    </div>
    <div v-if="report" class="agh-proxy-report" data-testid="precheck-report">
      <div class="agh-proxy-ok">{{ t('egress.precheckOk', { ms: report.latency_ms }) }}</div>
      <EgressSummary v-if="report.egress" :egress="report.egress" />
    </div>
  </div>
</template>

<style scoped>
.agh-proxy { width: 100%; }
.agh-proxy-row { display: flex; gap: 8px; }
.agh-proxy-ok { font-size: 12px; line-height: 1.5; color: var(--cxh-text); }
.agh-proxy-report {
  margin-top: 8px;
  padding: 8px 12px;
  border-radius: 8px;
  background: var(--cxh-surface-soft);
  border: 1px solid var(--cxh-border);
}
</style>
