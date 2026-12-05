<script setup lang="ts">
// 额外开放协议 (design #25 §UB.1): the protocols the account type does not
// declare and a conversion serves, ticked for every model of the account.
// Each row names what a request on the protocol is sent upstream as, the
// grade of the conversion, who converts each side and what the converter
// says it cannot carry. A new account starts with the ticks its plugin
// suggests, and says so; "restore" goes back to them. A ticked id no
// conversion serves now has no row: it is listed below, removable, and works
// again when its converter is back. The ticks only reach models without a
// rule, which the card says once a rule exists. The rows go by what the
// protocol carries (chat, images, embeddings, ...), a titled section each
// when there is more than one, then by platform.
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { SAlert, SBadge, SCheckbox, SDisclosure, SHint, SLink } from '@sub2api/ui'
import type { ConverterProvider } from '@/api/types'
import ConversionGradeBadge from '@/components/ConversionGradeBadge.vue'
import { lt } from '@/i18n'
import { usePluginStore } from '@/stores/plugins'
import { columnState, extraOverride, type ProtocolColumn } from './protocolBinding'
import { byDomain, useDomainName } from './protocolDomains'
import { useProtocolLabels } from './protocolLabels'
import UnknownProtocolChips from './UnknownProtocolChips.vue'
import type { ProtocolEditor } from './useProtocolEdit'

const props = defineProps<{
  editor: ProtocolEditor
  /** Messages of the server's errors of `extra_protocols`. */
  errors?: string[]
  disabled?: boolean
  /** Platforms the account type declares: a protocol of one of them is listed first, as of the same platform. */
  platforms?: string[]
}>()
const emit = defineEmits<{ (e: 'show-rules'): void }>()
const { t } = useI18n()
const labels = useProtocolLabels()
const domainName = useDomainName()
const plugins = usePluginStore()
const { columns, extra, prefilled, staleExtra, extraDiffers, rules } = props.editor

/** The conversions by domain, then under "same platform" and "other platforms", in the server's order; a group without rows is left out. */
const domains = computed(() => {
  const same = (c: ProtocolColumn) => !!props.platforms?.includes(c.platform)
  return byDomain(columns.value.cross, c => c.conversion?.domain).map(d => ({
    domain: d.domain,
    groups: [
      { key: 'sameFamily', rows: d.items.filter(same) },
      { key: 'otherFamily', rows: d.items.filter(c => !same(c)) }
    ].filter(g => g.rows.length)
  }))
})
const overridden = computed(() => (extra.value.length ? extraOverride(rules.value) : 0))

const CORE = 'core'
const thirdParty = (c: ProtocolColumn) => !!(c.conversion?.inbound.third_party || c.conversion?.outbound.third_party)
/** The two sides are the core's: nothing to name. */
const builtin = (c: ProtocolColumn) => [c.conversion?.inbound, c.conversion?.outbound].every(p => !p || p.provider === CORE)
/** A side's provider: "built-in", or the plugin with its version. */
const providerName = (p: ConverterProvider) => (p.provider === CORE ? t('accounts.protocols.extra.builtin') : `${lt(plugins.plugin(p.provider)?.name) || p.provider}${p.version ? ` v${p.version}` : ''}`)
const sides = (c: ProtocolColumn) => (['inbound', 'outbound'] as const).map(side => ({ side, provider: c.conversion![side] }))
</script>

<template>
  <div class="space-y-2" data-testid="extra-protocols">
    <div class="flex flex-wrap items-center justify-between gap-2">
      <SHint v-if="prefilled && !extraDiffers" size="xs" data-testid="extra-protocols-prefilled">{{ t('accounts.protocols.extra.prefilled', { n: prefilled }) }}</SHint>
      <SLink v-if="extraDiffers" as="button" class="ms-auto text-xs" :disabled="disabled" data-testid="extra-protocols-reset" @click="editor.resetExtraToSuggested()">{{ t('accounts.protocols.extra.resetSuggested') }}</SLink>
    </div>
    <SHint v-if="!columns.cross.length" size="xs" data-testid="extra-protocols-none">{{ t('accounts.protocols.extra.none') }}</SHint>
    <div v-for="d in domains" :key="d.domain" class="space-y-2" :data-domain="d.domain">
    <h3 v-if="domains.length > 1" class="text-xs font-semibold text-fg" data-testid="extra-protocols-domain">{{ domainName(d.domain) }}</h3>
    <section v-for="g in d.groups" :key="g.key" :data-group="g.key">
      <h4 class="mb-1 text-xxs font-semibold uppercase tracking-wide text-fg-muted">{{ t(`accounts.protocols.extra.${g.key}`) }}</h4>
      <ul class="divide-y divide-line rounded-xl border border-line">
        <li v-for="c in g.rows" :key="c.key" class="space-y-1 px-3 py-2" :data-protocol="c.key">
          <div class="flex flex-wrap items-center gap-x-3 gap-y-1">
            <SCheckbox
              :model-value="columnState(extra, c) === 'on'"
              :indeterminate="columnState(extra, c) === 'partial'"
              :disabled="disabled"
              :label="labels.columnName(c)"
              class="min-w-[11rem] font-medium"
              @update:model-value="editor.toggleExtra(c)"
            />
            <span class="text-xs text-fg-subtle" data-testid="extra-protocol-target">{{ t('accounts.protocols.extra.target', { target: labels.targetName(c) }) }}</span>
            <ConversionGradeBadge :grade="c.grade" size="xs" />
            <SBadge v-if="c.conversion?.suggested" tone="info" size="xs" data-testid="extra-protocol-suggested">{{ t('accounts.protocols.extra.suggested') }}</SBadge>
            <SBadge v-if="thirdParty(c)" tone="warning" size="xs" data-testid="extra-protocol-third-party">{{ t('accounts.protocols.extra.thirdParty') }}</SBadge>
          </div>
          <p v-if="c.conversion" class="text-xs text-fg-subtle" data-testid="extra-protocol-converter">
            <template v-if="builtin(c)">{{ t('accounts.protocols.extra.converterBuiltin') }}</template>
            <template v-else>
              {{ t('accounts.protocols.extra.converter') }}
              <span v-for="(s, i) in sides(c)" :key="s.side" :data-side="s.side">
                <template v-if="i"> · </template>{{ t(`accounts.protocols.extra.${s.side}`) }}
                <SLink v-if="s.provider.provider !== CORE" :to="`/plugins/${encodeURIComponent(s.provider.provider)}`">{{ providerName(s.provider) }}</SLink>
                <template v-else>{{ providerName(s.provider) }}</template>
              </span>
            </template>
          </p>
          <div v-if="c.conversion?.lossy_hints.length" class="text-xs text-warning-600 dark:text-warning-400" data-testid="extra-protocol-lossy">
            <p>{{ t('accounts.protocols.extra.lossy', { hint: c.conversion.lossy_hints[0] }) }}</p>
            <SDisclosure v-if="c.conversion.lossy_hints.length > 1" :label="t('accounts.protocols.extra.lossyMore', { n: c.conversion.lossy_hints.length - 1 })">
              <ul class="list-disc space-y-0.5 pl-4">
                <li v-for="hint in c.conversion.lossy_hints.slice(1)" :key="hint">{{ hint }}</li>
              </ul>
            </SDisclosure>
          </div>
        </li>
      </ul>
    </section>
    </div>
    <SAlert v-if="staleExtra.length" tone="warning" dense data-testid="extra-protocols-stale">
      <span class="flex flex-wrap items-center gap-1.5">
        {{ t('accounts.protocols.extra.stale') }}
        <UnknownProtocolChips :ids="staleExtra" :disabled="disabled" @remove="editor.removeExtra" />
      </span>
    </SAlert>
    <SAlert v-if="overridden === 'all'" tone="info" dense data-testid="extra-protocols-overridden-all">
      {{ t('accounts.protocols.extra.overriddenAll') }}
      <SLink as="button" class="ms-1" @click="emit('show-rules')">{{ t('accounts.protocols.extra.showRules') }}</SLink>
    </SAlert>
    <SHint v-else-if="overridden" size="xs" data-testid="extra-protocols-overridden-some">{{ t('accounts.protocols.extra.overriddenSome', { n: overridden }) }}</SHint>
    <SHint v-for="line in errors" :key="line" tone="danger" size="xs" data-testid="extra-protocols-error">{{ line }}</SHint>
    <SHint v-if="columns.cross.length" size="xs">{{ t('accounts.protocols.extra.lossPolicyHint') }}</SHint>
  </div>
</template>
