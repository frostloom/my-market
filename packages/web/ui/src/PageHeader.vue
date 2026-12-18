<script setup lang="ts">
defineProps<{ title: string; subtitle?: string }>()
</script>

<template>
  <header class="heading">
    <div>
      <div class="cap">{{ subtitle ?? 'MY MARKET' }}</div>
      <h1>{{ title }}</h1>
    </div>
    <div class="row"><slot /></div>
  </header>
</template>
