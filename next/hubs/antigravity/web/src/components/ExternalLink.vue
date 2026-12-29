<script setup lang="ts">
import { TopRight } from '@element-plus/icons-vue'
import { computed } from 'vue'
import { t } from '@/kit'
import type { TagType } from '@/utils/format'
import { safeExternalUrl } from '@/utils/links'

/** Opens an address the Hub reported in a new tab; an unsafe address is never rendered as a link. */
const props = withDefaults(
  defineProps<{ url: string; label: string; type?: TagType; size?: 'small' | 'default' }>(),
  { type: 'primary', size: 'small' }
)

const href = computed(() => safeExternalUrl(props.url))
</script>

<template>
  <el-button
    v-if="href"
    class="agh-external-link"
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
  <span v-else class="agh-unsafe-link" data-testid="unsafe-link">{{ t('accounts.unsafeLink') }}</span>
</template>

<style scoped>
.agh-external-link { text-decoration: none; }
.agh-unsafe-link { font-size: 12px; color: var(--cxh-danger-text); }
</style>
