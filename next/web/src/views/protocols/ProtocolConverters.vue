<script setup lang="ts">
// The converters of a protocol (design #25 §UB.2.3): the providers of the
// inbound side, one of which an administrator hands the side to, and the
// outbound side, which is the owner's only.
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { SBadge, SButton, SHint, SRadio, SSectionTitle, type Tone } from '@sub2api/ui'
import type { ProtocolInfo } from '@/api/types'
import { useOptionalT } from '@/composables/optionalText'
import { useAuthStore } from '@/stores/auth'
import { formatDateTime } from '@/utils/format'
import { switchInbound } from './converterSwitch'
import { currentProvider, inboundOptions, pluginServes, type InboundOption } from './protocols'
import { useProviderNames } from './providerNames'

const props = defineProps<{ protocol: ProtocolInfo; name: string }>()
/** The side was switched, or the server's view differs: the page reloads. */
const emit = defineEmits<{ (e: 'changed'): void }>()
const { t } = useI18n()
const tr = useOptionalT()
const auth = useAuthStore()
const names = useProviderNames()

const options = computed(() => inboundOptions(props.protocol))
const current = computed(() => currentProvider(props.protocol))
const selected = ref('')
/** Some other provider can take the side. */
const switchable = computed(() => options.value.some((o) => o.selectable && o.provider !== current.value))
watch(current, (v) => (selected.value = v), { immediate: true })
const busy = ref(false)

const STATE: Record<InboundOption['state'], { tone: Tone; key: string }> = {
  owner: { tone: 'success', key: 'owner' },
  replaced: { tone: 'warning', key: 'activeReplaced' },
  inactive: { tone: 'gray', key: 'inactive' },
  none: { tone: 'gray', key: 'notProvided' }
}
/** Why a converter is not in effect; a code the console does not know is shown as it is. */
const reasonText = (code: string) => (code ? tr(`protocols.reasons.${code}`, undefined, code) : '')
const chosen = computed(() => props.protocol.inbound.choice)

async function apply() {
  busy.value = true
  const outcome = await switchInbound(t, props.protocol, selected.value, { protocol: props.name, provider: names.providerName })
  busy.value = false
  if (outcome !== 'none') emit('changed')
}
</script>

<template>
  <div class="flex flex-col gap-6" data-testid="protocol-converters">
    <section class="flex flex-col gap-3">
      <div>
        <SSectionTitle :title="t('protocols.drawer.inbound')" />
        <SHint size="xs">{{ t('protocols.drawer.inboundHint') }}</SHint>
      </div>
      <SHint v-if="!options.length" data-testid="inbound-none">{{ t('protocols.drawer.noConverter') }}</SHint>
      <div role="radiogroup" :aria-label="t('protocols.drawer.inbound')" class="flex flex-col gap-3">
        <div v-for="o in options" :key="o.provider" class="flex flex-col gap-1" :data-testid="`inbound-option-${o.provider}`">
          <SRadio :model-value="selected" :value="o.provider" name="protocol-inbound" :disabled="!o.selectable || busy || !auth.has('plugin:manage')" @update:model-value="selected = String($event)">
            <span class="flex flex-wrap items-center gap-2">
              <span class="font-medium">{{ names.versioned(o) }}</span>
              <SHint v-if="o.provider === protocol.owner" inline size="xs">{{ t('protocols.provider.ownerMark') }}</SHint>
              <SBadge :tone="STATE[o.state].tone" size="xs">{{ t(`protocols.state.${STATE[o.state].key}`) }}</SBadge>
            </span>
          </SRadio>
          <div class="ml-6 flex flex-col gap-0.5">
            <SHint v-if="reasonText(o.reason)" size="xs" data-testid="inbound-reason">{{ reasonText(o.reason) }}</SHint>
            <SHint v-if="o.state === 'replaced' && chosen.chosen_by" size="xs" data-testid="inbound-chosen">
              {{ t('protocols.drawer.chosenBy', { user: chosen.chosen_by, time: formatDateTime(chosen.chosen_at) }) }}
            </SHint>
            <SHint v-if="o.provider === current && pluginServes(protocol)" size="xs" :tone="protocol.health.failures_1h ? 'warning' : 'muted'" data-testid="inbound-health">
              {{ t('protocols.health.failures', { n: protocol.health.failures_1h }) }} · {{ t('protocols.health.latency', { ms: protocol.health.p99_ms }) }}
            </SHint>
          </div>
        </div>
      </div>
      <!-- Nothing to switch to: no button (most protocols have the core's converter alone). -->
      <div v-if="auth.has('plugin:manage') && switchable" class="flex justify-end">
        <SButton variant="primary" :disabled="selected === current" :loading="busy" data-testid="inbound-switch" @click="apply">{{ t('protocols.drawer.switch') }}</SButton>
      </div>
    </section>

    <section class="flex flex-col gap-3">
      <div>
        <SSectionTitle :title="t('protocols.drawer.outbound')" />
        <SHint size="xs">{{ t('protocols.drawer.outboundHint') }}</SHint>
      </div>
      <div v-if="protocol.outbound.active" class="flex flex-wrap items-center gap-2" data-testid="outbound-active">
        <span class="font-medium">{{ names.versioned(protocol.outbound.active) }}</span>
        <SBadge tone="success" size="xs">{{ t('protocols.state.owner') }}</SBadge>
      </div>
      <SHint v-else data-testid="outbound-none">{{ t('protocols.drawer.noConverter') }}</SHint>
      <SHint v-if="!protocol.outbound.replaceable" size="xs">{{ t('protocols.outboundFixed') }}</SHint>
      <div v-for="c in protocol.outbound.candidates" :key="c.provider" class="flex flex-wrap items-center gap-2 text-sm" data-testid="outbound-candidate">
        <span>{{ names.versioned(c) }}</span>
        <SBadge size="xs">{{ t('protocols.state.inactive') }}</SBadge>
        <SHint inline size="xs">{{ reasonText(c.reason ?? '') }}</SHint>
      </div>
    </section>
  </div>
</template>
