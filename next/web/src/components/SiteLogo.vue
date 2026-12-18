<script setup lang="ts">
// The site's logo: the uploaded image, else (or when it fails to load) the default gradient "S".
import { ref, watch } from 'vue'
import { useSiteStore } from '@/stores/site'

const props = withDefaults(defineProps<{ size?: 'md' | 'lg' }>(), { size: 'md' })
const site = useSiteStore()

const SIZES = {
  md: { box: 'h-8 w-8 rounded-lg', mark: 'text-sm' },
  lg: { box: 'h-12 w-12 rounded-2xl', mark: 'text-xl shadow-lg shadow-primary-500/30' }
}

const broken = ref(false)
watch(
  () => site.logoUrl,
  () => (broken.value = false)
)
</script>

<template>
  <img
    v-if="site.logoUrl && !broken"
    :src="site.logoUrl"
    :alt="site.name"
    class="shrink-0 object-contain"
    :class="SIZES[props.size].box"
    data-testid="site-logo-image"
    @error="broken = true"
  />
  <div
    v-else
    class="flex shrink-0 items-center justify-center bg-gradient-to-br from-primary-500 to-primary-700 font-bold text-white"
    :class="[SIZES[props.size].box, SIZES[props.size].mark]"
    aria-hidden="true"
    data-testid="site-logo-default"
  >
    S
  </div>
</template>
