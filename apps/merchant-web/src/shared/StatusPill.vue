<script setup lang="ts">
import { computed } from 'vue'

/**
 * A state, as a pill.
 *
 * <p>The tone is chosen by the state's meaning, not by the screen: a queue's
 * pending row and a campaign's failed row are both "a person has to act", so
 * both are seal. Screens pass their own label and tone through, which keeps the
 * one place that knows the state vocabulary the one place that colours it.
 */
const props = withDefaults(
  defineProps<{ label: string; tone?: 'seal' | 'amber' | 'pine' | 'slate' | 'neutral' }>(),
  { tone: 'neutral' },
)

const className = computed(() => `pill pill--${props.tone}`)
</script>

<template>
  <span :class="className">
    <span class="pill__dot" aria-hidden="true" />
    {{ label }}
  </span>
</template>
