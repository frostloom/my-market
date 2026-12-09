<script setup lang="ts">
import type { Shop } from '../shared/api'

/**
 * The shops the merchant runs.
 *
 * <p>Read-only: opening a shop is the platform's decision, and this page is
 * where a merchant sees which ones they already have and what role they hold.
 * The switcher at the top of the shell is the shortcut; this is the record.
 */
defineProps<{ shops: Shop[]; current: number | null }>()

const emit = defineEmits<{ choose: [shopId: number] }>()

const ROLE_LABELS: Record<string, string> = {
  OWNER: '店主',
  STAFF: '店员',
}
</script>

<template>
  <div class="shops">
    <div class="head">
      <h1>我的店铺</h1>
      <span class="section__hint">开店申请通过后由平台生成</span>
    </div>

    <ul class="list">
      <li
        v-for="shop in shops"
        :key="shop.shopId"
        class="shop"
        :class="{ 'is-current': shop.shopId === current }"
        data-test="shop"
      >
        <div class="shop__body">
          <p class="shop__name" data-test="shop-name">{{ shop.name }}</p>
          <p class="shop__meta num">店铺编号 {{ shop.shopId }}</p>
        </div>
        <span class="pill pill--brand" data-test="shop-role">
          {{ ROLE_LABELS[shop.role] ?? shop.role }}
        </span>
        <span v-if="shop.status !== 'ACTIVE'" class="pill pill--slate">{{ shop.status }}</span>
        <button
          v-if="shop.shopId !== current"
          type="button"
          class="btn-quiet"
          :data-test="`switch-${shop.shopId}`"
          @click="emit('choose', shop.shopId)"
        >
          切换到此店
        </button>
        <span v-else class="shop__current">当前店铺</span>
      </li>
    </ul>
  </div>
</template>

<style scoped>
.shops {
  max-width: 48rem;
}

.head {
  display: flex;
  align-items: baseline;
  gap: 0.75rem;
  margin-bottom: 0.9rem;
}

.head h1 {
  font-size: 20px;
  font-weight: 600;
}

.list {
  display: grid;
  gap: 0.6rem;
  margin: 0;
  padding: 0;
  list-style: none;
}

.shop {
  display: flex;
  align-items: center;
  gap: 0.75rem;
  padding: 0.9rem 1.1rem;
  border: 1px solid transparent;
  border-radius: var(--radius);
  background: var(--surface);
}

.shop.is-current {
  border-color: var(--brand-line);
  background: var(--brand-soft);
}

.shop__body {
  flex: 1;
  min-width: 0;
}

.shop__name {
  font-size: 15px;
  font-weight: 600;
}

.shop__meta {
  margin-top: 0.1rem;
  color: var(--ink-3);
  font-size: 12px;
}

.shop__current {
  color: var(--brand);
  font-size: 12.5px;
  font-weight: 600;
}
</style>
