<script setup lang="ts">
const props = defineProps<{ status?: string | null; label?: string }>()
const tone = () => {
  const value = (props.status ?? '').toUpperCase()
  if (/(FAILED|REJECTED|CANCELLED|EXPIRED|REFUND_FAILED|COMPENSATION_FAILED)/.test(value)) return 'danger'
  if (/(PENDING|REQUESTED|PAUSED|PROCESSING|UNKNOWN|AWAITING)/.test(value)) return 'warn'
  if (/(SUCCEEDED|PAID|COMPLETED|DELIVERED|PUBLISHED|ACTIVE|APPROVED|AVAILABLE|CONFIRMED)/.test(value)) return 'ok'
  return 'gray'
}
</script>

<template>
  <span class="flag" :class="tone()">{{ label ?? status ?? '-' }}</span>
</template>
