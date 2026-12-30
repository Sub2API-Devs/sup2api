<script setup lang="ts">
import { computed } from 'vue'
import { formatDateTime } from '@subhub/web-kit'
import type { EgressReport } from '@/api/types'
import { localizeBilingualMessage, t } from '@/kit'
import { asnMeta, formatIdList } from '@/utils/format'

/** The result of an exit check: where the traffic leaves and what speaks against that place. */
const props = defineProps<{ egress: EgressReport }>()

const SUBNET_WARNING_RE = /(?:^|\/)\s*shares \/24 subnet\b/i
const TAINTED_WARNING_RE = /(?:^|\/)\s*egress ip previously used by banned account\b/i
const ROTATING_WARNING_RE = /(?:^|\/)\s*rotating proxy gateway\b/i

function isDuplicateStructuredWarning(raw: string, egress: EgressReport, rotatingShown: boolean): boolean {
  if (egress.subnet_peers.length > 0 && SUBNET_WARNING_RE.test(raw)) return true
  if (egress.tainted_by && TAINTED_WARNING_RE.test(raw)) return true
  if (rotatingShown && ROTATING_WARNING_RE.test(raw)) return true
  return false
}

const asn = computed(() => asnMeta(props.egress))
const place = computed(() => [props.egress.country, props.egress.region, props.egress.city].filter(Boolean).join(' · '))
const isRotating = computed(() => ['rotating', 'dynamic'].includes(props.egress.asn_kind))
const warnings = computed(() =>
  props.egress.warnings
    .filter((raw) => !isDuplicateStructuredWarning(raw, props.egress, isRotating.value))
    .map(localizeBilingualMessage)
)
</script>

<template>
  <div class="agh-egress">
    <div v-if="egress.ip || place" class="agh-egress-line">
      <span v-if="egress.ip" class="cxh-mono agh-egress-ip">{{ egress.ip }}</span>
      <span v-if="place" class="agh-egress-note" data-testid="egress-place">{{ place }}</span>
    </div>
    <div class="agh-egress-line">
      <el-tag size="small" :type="asn.type" data-testid="egress-asn">{{ asn.label }}</el-tag>
      <el-tag v-if="egress.verdict === 'blocked'" size="small" type="danger" effect="dark">{{ t('egress.verdictBlocked') }}</el-tag>
      <el-tag v-else-if="egress.verdict === 'warn'" size="small" type="warning">{{ t('egress.verdictWarn') }}</el-tag>
    </div>
    <div v-if="egress.org" class="agh-egress-note cxh-ellipsis" :title="egress.org">{{ egress.org }}</div>
    <div v-if="egress.subnet24" class="agh-egress-note cxh-mono">{{ egress.subnet24 }}</div>
    <div v-if="egress.subnet_peers.length" class="agh-egress-warn" data-testid="egress-peers">
      {{ t('egress.peers', { peers: formatIdList(egress.subnet_peers) }) }}
    </div>
    <div v-if="egress.tainted_by" class="agh-egress-danger" data-testid="egress-tainted">
      {{ t('egress.tainted', { account: egress.tainted_by }) }}
    </div>
    <div v-if="isRotating" class="agh-egress-warn">{{ t('egress.rotatingHint') }}</div>
    <div v-for="warning in warnings" :key="warning" class="agh-egress-warn">{{ warning }}</div>
    <div v-if="egress.checked_at" class="agh-egress-note">
      {{ t('egress.checkedAt', { time: formatDateTime(egress.checked_at) }) }}
    </div>
  </div>
</template>

<style scoped>
.agh-egress { display: flex; flex-direction: column; gap: 2px; min-width: 0; font-size: 12px; line-height: 1.5; }
.agh-egress-line { display: flex; align-items: center; gap: 4px 6px; flex-wrap: wrap; }
.agh-egress-ip { font-weight: 600; color: var(--cxh-text); word-break: break-all; }
.agh-egress-note { color: var(--cxh-muted); }
.agh-egress-warn { color: var(--cxh-warn-text); }
.agh-egress-danger { color: var(--cxh-danger-text); }
</style>
