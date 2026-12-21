import { createApp } from 'vue'
import '@my-market/web-ui/theme.css'
import App from './App.vue'
import { oidc } from './api'
import { router } from './router'

window.addEventListener('my-market:unauthorized', () => {
  oidc.clearSession()
  const current = router.currentRoute.value
  if (current.path === '/signin') return
  const query: Record<string, string> = { reason: 'timeout' }
  if (current.fullPath && current.fullPath !== '/') query.redirect = current.fullPath
  void router.replace({ path: '/signin', query })
})

createApp(App).use(router).mount('#app')
