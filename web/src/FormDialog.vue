<script setup lang="ts">
import { onMounted, useId } from 'vue'
import { message } from './message'
import { useModal } from './useModal'

defineProps<{ title: string; busy: boolean; error?: string }>()
const emit = defineEmits<{ cancel: [] }>()
const titleId = useId()
// 新建表单只展示本次操作的反馈，避免把上一条全局错误移入弹窗。
onMounted(message.clear)
const dialog = useModal()
</script>

<template>
  <dialog ref="dialog" class="form-dialog" :aria-labelledby="titleId" @cancel.prevent="!busy && emit('cancel')">
    <h2 :id="titleId">{{ title }}</h2>
    <p v-if="error" class="message error" role="alert">{{ error }}</p>
    <slot />
  </dialog>
</template>
