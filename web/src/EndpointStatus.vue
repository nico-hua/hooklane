<script setup lang="ts">
import type { Endpoint } from './endpoints'

defineProps<{ endpoint: Endpoint; writable: boolean; busy: boolean }>()
defineEmits<{ toggle: [endpoint: Endpoint] }>()
</script>

<template>
  <button v-if="writable" class="endpoint-switch" type="button" role="switch"
    :aria-checked="endpoint.status === 'active'" :aria-label="endpoint.name + ' 启用状态'"
    :disabled="busy" @click="$emit('toggle', endpoint)">
    <span class="switch-track" aria-hidden="true"></span>{{ endpoint.status === 'active' ? '已启用' : '已停用' }}
  </button>
  <span v-else class="endpoint-status" :class="{ active: endpoint.status === 'active' }">
    {{ endpoint.status === 'active' ? '已启用' : '已停用' }}
  </span>
</template>
