<script setup lang="ts">
// A link the Hub or the upstream sent. One that is not a plain https page is shown as text, not as a link.
import { computed } from 'vue'
import { SCopyButton, SIcon, SLink } from '@sub2api/ui'
import { safeExternalUrl } from './externalUrl'
import type { HubUi } from './hubUi'

const props = defineProps<{ ui: HubUi; url: string; label?: string; copyLabel?: string; testid?: string }>()
const safeUrl = computed(() => safeExternalUrl(props.url))
</script>

<template>
  <SLink v-if="safeUrl" :href="safeUrl" external :class="ui.cls('link')" :data-testid="testid">
    <SIcon name="external" :class="ui.cls('icon')" />
    <span :class="ui.cls('break')">{{ label || safeUrl }}</span>
  </SLink>
  <span v-else :class="ui.cls('break')" :data-testid="testid && `${testid}-unsafe`">{{ url }}</span>
  <SCopyButton
    v-if="safeUrl && copyLabel"
    :text="safeUrl"
    :label="copyLabel"
    icon-only
    variant="secondary"
    size="sm"
    :data-testid="testid && `${testid}-copy`"
  />
</template>
