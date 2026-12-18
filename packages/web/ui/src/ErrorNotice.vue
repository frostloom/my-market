<script setup lang="ts">
import { errorMessage } from './index'
defineProps<{ error?: unknown }>()
</script>

<template>
  <div v-if="error" class="note error-note" role="alert">{{ errorMessage(error) }}</div>
</template>
