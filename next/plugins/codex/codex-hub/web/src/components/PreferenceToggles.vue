<script setup lang="ts">
import { computed } from 'vue'
import { Moon, Sunny } from '@element-plus/icons-vue'
import { usePreferences } from '@/composables/usePreferences'

const { isDark, t, toggleLocale, toggleTheme } = usePreferences()

const themeTip = computed(() => (isDark.value ? t('app.themeToLight') : t('app.themeToDark')))
</script>

<template>
  <div class="cxh-pref-group">
    <el-tooltip :content="themeTip" placement="bottom">
      <el-button
        size="small"
        :icon="isDark ? Sunny : Moon"
        :aria-label="themeTip"
        data-testid="btn-toggle-theme"
        @click="toggleTheme"
      />
    </el-tooltip>
    <el-tooltip :content="t('app.langToggleTip')" placement="bottom">
      <el-button
        size="small"
        class="cxh-lang-btn"
        :aria-label="t('app.langToggleTip')"
        data-testid="btn-toggle-locale"
        @click="toggleLocale"
      >
        {{ t('app.langToggleLabel') }}
      </el-button>
    </el-tooltip>
  </div>
</template>

<style scoped>
.cxh-pref-group {
  display: flex;
  align-items: center;
  gap: 6px;
}

.cxh-pref-group .el-button {
  margin-left: 0;
}

.cxh-lang-btn {
  font-weight: 600;
  min-width: 42px;
}
</style>
