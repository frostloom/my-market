import { createApp } from 'vue'
import '@my-market/web-ui/theme.css'
import App from './App.vue'
import { router } from './router'

window.addEventListener('my-market:unauthorized', () => {
  void router.push({ path: '/signin', query: { reason: 'timeout' } })
})

createApp(App).use(router).mount('#app')
