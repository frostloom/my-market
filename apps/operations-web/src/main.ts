import { createApp, h } from 'vue'
import MerchantConsole from './merchant/MerchantConsole.vue'
import { OperationsApi } from './shared/api'

/** The operations entry point: the merchant console, mounted with the real client. */
createApp({
  render: () => h(MerchantConsole, { api: new OperationsApi() }),
}).mount('#app')
