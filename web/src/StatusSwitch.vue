<script setup lang="ts">
defineProps<{ status: 'active' | 'disabled'; label: string; writable: boolean; busy: boolean }>()
defineEmits<{ toggle: [] }>()
</script>

<template>
  <button v-if="writable" class="endpoint-switch" type="button" role="switch"
    :aria-checked="status === 'active'" :aria-label="label"
    :disabled="busy" @click="$emit('toggle')">
    <span class="switch-track" aria-hidden="true"></span>{{ status === 'active' ? '已启用' : '已停用' }}
  </button>
  <span v-else class="endpoint-status" :class="{ active: status === 'active' }">
    {{ status === 'active' ? '已启用' : '已停用' }}
  </span>
</template>
