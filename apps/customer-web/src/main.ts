import { createApp } from 'vue'
import '@my-market/web-ui/theme.css'
import App from './App.vue'
import { router } from './router'

createApp(App).use(router).mount('#app')
