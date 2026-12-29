<script setup lang="ts">
// account.list.quota slot (`AntigravityPlanBadge`):
// Displays Google AI subscription tier (`Ultra` / `Pro` / `Free`) plus lightweight
// egress ASN / tainted-IP and Google One family group warning badges from the
// batched `/subscription/summary` snapshot cache.
import { computed, watch } from 'vue'
import { SBadge, SChip } from '@sub2api/ui'
import {
  classifyPlan,
  egressAlertOf,
  familyAlertOf,
  requestSubscriptionSummary,
  subscriptionAnswered,
  subscriptionSummaryOf
} from './caches'
import { localizeMessage, useAntigravityHost } from './host'

const props = defineProps<{ account: { id: number; name?: string; status?: string } }>()
const { t } = useAntigravityHost()

const ready = computed(() => subscriptionAnswered(props.account.id))
const summary = computed(() => subscriptionSummaryOf(props.account.id))
const plan = computed(() => classifyPlan(summary.value?.plan_type, summary.value?.plan_label))
const egressAlert = computed(() => egressAlertOf(summary.value?.egress))
const familyAlert = computed(() => familyAlertOf(summary.value?.family_group))

const egressText = computed(() => {
  const alert = egressAlert.value
  if (!alert) return ''
  if (alert.kind === 'tainted') return t('egress.badgeTainted')
  if (alert.kind === 'datacenter') return t('egress.badgeDatacenter')
  if (alert.kind === 'rotating') return t('egress.badgeRotating')
  return t('egress.badgeRisk')
})

const familyText = computed(() => {
  const alert = familyAlert.value
  if (!alert) return ''
  return alert.banned ? t('family.badgeBanned') : t('family.badgePeers', { n: alert.peerCount })
})

const hoverTitle = computed(() => {
  const parts: string[] = []
  const fullPlan = (summary.value?.plan_label || summary.value?.plan_type || plan.value.shortText).trim()
  if (fullPlan) parts.push(t('plan.title', { plan: fullPlan }))
  if (summary.value?.project_id) parts.push(t('plan.project', { id: summary.value.project_id }))
  const egress = summary.value?.egress
  if (egress?.ip) {
    const asn = localizeMessage(egress.asn_label || egress.org || '')
    parts.push(t('plan.egress', { ip: asn ? `${egress.ip} (${asn})` : egress.ip }))
  }
  if (summary.value?.family_group?.message) parts.push(localizeMessage(summary.value.family_group.message))
  return parts.join(' · ')
})

watch(
  () => props.account,
  (a) => requestSubscriptionSummary(a.id),
  { immediate: true }
)
</script>

<template>
  <span
    v-if="ready"
    class="antigravity-inline-badges"
    :title="hoverTitle || undefined"
    data-testid="antigravity-plan-badge"
    :data-plan="plan.kind"
  >
    <SChip v-if="plan.shortText" size="xs" :tone="plan.chipTone" data-testid="antigravity-plan-name">
      {{ plan.shortText }}
    </SChip>
    <SChip v-else size="xs" class="antigravity-chip-dashed" data-testid="antigravity-plan-name">
      {{ t('plan.unknown') }}
    </SChip>
    <SBadge v-if="egressAlert" size="xs" :tone="egressAlert.tone" dot data-testid="antigravity-egress-badge">
      {{ egressText }}
    </SBadge>
    <SBadge v-if="familyAlert" size="xs" :tone="familyAlert.tone" dot data-testid="antigravity-family-badge">
      {{ familyText }}
    </SBadge>
  </span>
</template>
