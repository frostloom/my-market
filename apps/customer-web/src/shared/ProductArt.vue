<script setup lang="ts">
import { computed } from 'vue'

/**
 * A product picture, drawn rather than fetched.
 *
 * <p>The catalogue carries no image, and a grey placeholder on every card would
 * make the grid look broken. The mark is the product's first character on a
 * tint chosen from its id, so a shelf of products reads as a shelf of different
 * things — and the same product keeps the same tint between pages and reloads.
 *
 * <p>The whole thing is decorative: the card's text names the product, so a
 * screen reader that also heard "机" would be read a picture caption.
 */
const props = withDefaults(
  defineProps<{ name: string; id: string; size?: 'card' | 'row' | 'thumb' }>(),
  { size: 'card' },
)

/**
 * A stable tint per product.
 *
 * <p>Hashing the id rather than the name keeps a renamed product on the same
 * colour, and hashing at all keeps neighbouring cards from looking identical.
 */
const TINTS = [
  ['#fff1eb', '#ff5000'],
  ['#f6ffed', '#389e0d'],
  ['#e6f4ff', '#1677ff'],
  ['#fff7e6', '#d46b08'],
  ['#f9f0ff', '#722ed1'],
  ['#fff0f6', '#c41d7f'],
] as const

const tint = computed(() => {
  let hash = 0
  for (let i = 0; i < props.id.length; i += 1) {
    hash = (hash * 31 + props.id.charCodeAt(i)) % 997
  }
  return TINTS[hash % TINTS.length]
})

const mark = computed(() => (props.name.trim().charAt(0) || '?').toUpperCase())
</script>

<template>
  <span
    class="art"
    :class="`art--${size}`"
    :style="{ background: tint[0], color: tint[1] }"
    aria-hidden="true"
  >
    {{ mark }}
  </span>
</template>

<style scoped>
.art {
  display: grid;
  flex: none;
  place-items: center;
  font-weight: 600;
  user-select: none;
}

.art--card {
  width: 100%;
  aspect-ratio: 1 / 1;
  border-radius: var(--radius) var(--radius) 0 0;
  font-size: 3.25rem;
}

.art--row {
  width: 64px;
  height: 64px;
  border-radius: var(--radius-sm);
  font-size: 1.6rem;
}

.art--thumb {
  width: 40px;
  height: 40px;
  border-radius: var(--radius-sm);
  font-size: 1rem;
}
</style>
