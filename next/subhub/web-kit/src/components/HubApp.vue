<script setup lang="ts">
import { useHubKit } from '../kit'

const { elLocale } = useHubKit().preferences
</script>

<template>
  <el-config-provider :locale="elLocale">
    <router-view />
  </el-config-provider>
</template>
