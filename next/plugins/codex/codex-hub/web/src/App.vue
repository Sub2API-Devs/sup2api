<script setup lang="ts">
import { usePreferences } from '@/composables/usePreferences'

const { elLocale } = usePreferences()
</script>

<template>
  <el-config-provider :locale="elLocale">
    <router-view />
  </el-config-provider>
</template>
