<script setup lang="ts">
defineProps<{ title?: string; hint?: string }>()
</script>

<template>
  <div class="panel empty-state">
    <h3>{{ title ?? '暂无数据' }}</h3>
    <p v-if="hint">{{ hint }}</p>
    <slot />
  </div>
</template>
