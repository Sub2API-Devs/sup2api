<script setup lang="ts">
// The platforms an account serves, under its name in the list
// (DESIGN-2026-11-17-PROTOCOL-BINDING §5.2): the platforms of its type by the
// protocols the account opens ("partial n/m" when it closes some), then the
// platforms reached through a conversion, marked: by an extra protocol the
// account ticked (§UB.1.6) or for the models of a rule. Hovering a mark lists
// the protocols, and the models of a conversion. A ticked protocol no
// converter serves now shows as a warning beside the marks.
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import type { Account, AccountType } from '@/api/types'
import PlatformIcon from '@/components/platform/PlatformIcon.vue'
import ProblemIcon from '@/components/ProblemIcon.vue'
import { accountMarks, staleExtras, type AccountMark } from './protocols/extraProtocols'
import type { ProtocolColumn } from './protocols/protocolBinding'
import { useProtocolLabels } from './protocols/protocolLabels'

const props = defineProps<{ account: Partial<Pick<Account, 'models' | 'protocols' | 'extra_protocols' | 'model_protocols'>>; accountType?: AccountType }>()
const { t } = useI18n()
const labels = useProtocolLabels()

const marks = computed(() => (props.accountType ? accountMarks(props.account, props.accountType) : []))
const stale = computed(() => (props.accountType ? staleExtras([props.account], props.accountType) : []))
const partial = (m: AccountMark) => !m.converted && m.columns.length < m.total
const sep = computed(() => t('common.listSeparator'))
const ownName = (c: ProtocolColumn) => (c.via === 'adapted' ? t('accounts.protocols.marks.adapted', { name: labels.protocolName(c.key) }) : labels.protocolName(c.key))

/** A converted platform: the extra protocols open on it, then the protocols rules turn on with their models. */
function conversionDetail(m: AccountMark, platform: string): string {
  const extras = m.extras.map(s => t(`accounts.protocols.marks.${s.overridden ? 'extraMost' : 'extraAll'}`, { name: labels.protocolName(s.protocol, s.option?.label), n: s.overridden }))
  const lines = [
    extras.length && t('accounts.protocols.marks.extra', { platform, protocols: extras.join(sep.value) }),
    m.columns.length && t('accounts.protocols.marks.conversion', { platform, protocols: m.columns.map(c => labels.protocolName(c.key)).join(sep.value), n: m.models.length, models: m.models.map(labels.modelName).join(sep.value) })
  ]
  return lines.filter(Boolean).join('\n')
}

function detail(m: AccountMark): string {
  const platform = labels.platformLabel(m.platform)
  if (m.converted) return conversionDetail(m, platform)
  if (!m.total) return platform
  if (!m.columns.length) return t('accounts.protocols.marks.ownNone', { platform })
  return t(partial(m) ? 'accounts.protocols.marks.own' : 'accounts.protocols.marks.ownAll', { platform, protocols: m.columns.map(ownName).join(sep.value) })
}
</script>

<template>
  <span v-if="marks.length || stale.length" class="inline-flex shrink-0 items-center gap-1" data-testid="account-platforms">
    <span v-for="m in marks" :key="`${m.platform}:${m.converted}`" class="inline-flex items-center gap-0.5" :data-converted="m.converted || undefined">
      <span class="relative inline-flex">
        <PlatformIcon :id="m.platform" :detail="detail(m)" />
        <span v-if="m.converted" class="absolute -right-1.5 -top-1.5 rounded bg-warning-500 px-0.5 text-[8px] font-bold leading-3 text-white" aria-hidden="true" data-testid="account-platform-converted">{{ t('accounts.protocols.marks.converted') }}</span>
      </span>
      <span v-if="partial(m)" class="rounded border border-info-400 px-1 text-[10px] leading-3 text-info-600 dark:text-info-300" :title="detail(m)" data-testid="account-platform-partial">{{ t('accounts.protocols.marks.partial', { open: m.columns.length, total: m.total }) }}</span>
      <span v-if="m.converted" class="w-1" aria-hidden="true" />
    </span>
    <ProblemIcon v-if="stale.length" :text="t('accounts.protocols.marks.stale', { protocols: stale.map(id => labels.protocolName(id)).join(sep) })" data-testid="account-protocols-stale" />
  </span>
</template>
