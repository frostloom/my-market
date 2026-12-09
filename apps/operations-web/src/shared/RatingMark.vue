<script setup lang="ts">
import { computed } from 'vue'

/**
 * A 1–5 rating as marks plus its number.
 *
 * <p>The number stays: a row of stars alone is unreadable at a glance and
 * useless to anyone with a screen reader. The marks are decorative, so they are
 * hidden from assistive tech and the text carries the value.
 */
const props = defineProps<{ rating: number }>()

const clamped = computed(() => Math.max(0, Math.min(5, Math.round(props.rating))))
</script>

<template>
  <span class="rating" :aria-label="`${clamped} 星`">
    <span class="rating__marks" aria-hidden="true">
      <span v-for="n in 5" :key="n" class="rating__mark" :class="{ 'is-on': n <= clamped }" />
    </span>
    <span class="rating__value num">{{ clamped }}</span>
  </span>
</template>

<style scoped>
.rating {
  display: inline-flex;
  align-items: center;
  gap: 0.45rem;
}

.rating__marks {
  display: inline-flex;
  gap: 2px;
}

.rating__mark {
  width: 7px;
  height: 7px;
  border: 1px solid var(--ink-3);
  border-radius: 1px;
  transform: rotate(45deg);
}

.rating__mark.is-on {
  border-color: var(--seal);
  background: var(--seal);
}

.rating__value {
  color: var(--ink-2);
  font-size: 12px;
}
</style>
