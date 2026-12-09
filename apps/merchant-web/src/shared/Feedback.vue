<script setup lang="ts">
/**
 * The queue's two standing answers: an error, or a confirmation.
 *
 * <p>Both live in the same place on every screen so an operator who has looked
 * at one queue knows where to look on the next. A refusal is stated, not
 * apologised for, and keeps its text — the server's message is the diagnosis.
 */
defineProps<{ error?: string; notice?: string }>()
</script>

<template>
  <div v-if="error || notice" class="messages">
    <p v-if="error" class="alert alert--error" data-test="error" role="alert">{{ error }}</p>
    <p v-if="notice" class="alert alert--notice" data-test="notice">{{ notice }}</p>
  </div>
</template>

<style scoped>
.messages {
  display: grid;
  gap: 0.5rem;
  margin-bottom: 1.25rem;
}
</style>
