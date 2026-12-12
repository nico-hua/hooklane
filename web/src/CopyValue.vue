<script setup lang="ts">
import { copyText } from './display'
import Icon from './Icon.vue'

defineProps<{ label: string; value: string }>()
</script>

<template>
  <span class="copy-value">
    <span>{{ value }}</span>
    <button class="work-icon-button" type="button" :aria-label="'复制' + label" :title="'复制' + label"
      @click="copyText(value, label)"><Icon name="copy" /></button>
  </span>
</template>
