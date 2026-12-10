<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref, useId } from 'vue'

defineProps<{ title: string; busy: boolean; error?: string }>()
const emit = defineEmits<{ cancel: [] }>()
const dialog = ref<HTMLDialogElement>()
const titleId = useId()
onMounted(() => dialog.value?.showModal())
onBeforeUnmount(() => dialog.value?.close())
</script>

<template>
  <dialog ref="dialog" class="form-dialog" :aria-labelledby="titleId" @cancel.prevent="!busy && emit('cancel')">
    <h2 :id="titleId">{{ title }}</h2>
    <p v-if="error" class="message error" role="alert">{{ error }}</p>
    <slot />
  </dialog>
</template>
