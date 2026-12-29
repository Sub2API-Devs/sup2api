<script setup lang="ts">
import { TopRight } from '@element-plus/icons-vue'
import { computed } from 'vue'
import { useHubKit } from '../kit'
import { safeExternalUrl } from '../utils/externalUrl'
import type { TagType } from '../utils/format'

/** Opens an address the Hub reported in a new tab; an unsafe address is never rendered as a link. */
const props = withDefaults(defineProps<{ url: string; label: string; type?: TagType; size?: 'small' | 'default' }>(), {
  type: 'primary',
  size: 'small'
})

const { t } = useHubKit().preferences
const href = computed(() => safeExternalUrl(props.url))
</script>

<template>
  <el-button
    v-if="href"
    class="cxh-external-link"
    tag="a"
    :href="href"
    :title="href"
    target="_blank"
    rel="noopener noreferrer"
    :type="type"
    :size="size"
    :icon="TopRight"
    plain
  >
    {{ label }}
  </el-button>
  <span v-else class="cxh-unsafe-link" data-testid="unsafe-link">{{ t('common.unsafeLink') }}</span>
</template>

<style scoped>
.cxh-external-link { text-decoration: none; }
.cxh-unsafe-link { font-size: 12px; color: var(--cxh-danger-text); }
</style>
