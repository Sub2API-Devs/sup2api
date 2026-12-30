import { createApp } from 'vue'
import ElementPlus from 'element-plus'
import 'element-plus/dist/index.css'
import 'element-plus/theme-chalk/dark/css-vars.css'
import '@subhub/web-kit/styles/hub-theme.css'
import { HubApp, createHubRouter } from '@subhub/web-kit'
import { kit } from '@/kit'
import AccountsView from '@/views/AccountsView.vue'
import SettingsView from '@/views/SettingsView.vue'

kit.preferences.initPreferences()

createApp(HubApp)
  .use(ElementPlus)
  .use(kit)
  .use(createHubRouter({ kit, accountsView: AccountsView, settingsView: SettingsView }))
  .mount('#app')
