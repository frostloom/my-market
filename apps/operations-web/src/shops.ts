import { ref } from 'vue'
import { api } from './api'

export const shops = ref<Array<Record<string, any>>>([])
export const selectedShopId = ref<number | undefined>(undefined)

export async function loadShops(force = false): Promise<void> {
  if (shops.value.length && !force) return
  shops.value = (await api.myShops()) as Array<Record<string, any>>
  if (!selectedShopId.value && shops.value.length) {
    selectedShopId.value = Number(shops.value[0].shopId)
  }
}
