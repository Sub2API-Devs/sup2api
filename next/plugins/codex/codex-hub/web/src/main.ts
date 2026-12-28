import { createApp } from 'vue'
import ElementPlus from 'element-plus'
import 'element-plus/dist/index.css'
import 'element-plus/theme-chalk/dark/css-vars.css'
import './styles/main.css'
import { initPreferences } from './composables/usePreferences'
import App from './App.vue'
import router from './router'

initPreferences()

const app = createApp(App)
app.use(ElementPlus)
app.use(router)
app.mount('#app')
