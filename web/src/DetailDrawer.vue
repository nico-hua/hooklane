<script setup lang="ts">
import { useId } from 'vue'
import Icon from './Icon.vue'
import { useModal } from './useModal'

const props = defineProps<{ title: string; busy?: boolean }>()
const emit = defineEmits<{ close: [] }>()
const dialog = useModal()
const titleId = useId()

function close() {
  if (!props.busy) emit('close')
}

function backdrop(event: MouseEvent) {
  const el = dialog.value
  if (el && event.target === el && event.clientX < el.getBoundingClientRect().left) close()
}
</script>

<template>
  <dialog ref="dialog" class="detail-drawer" :aria-labelledby="titleId" @cancel.prevent="close" @click="backdrop">
    <header class="drawer-heading">
      <h2 :id="titleId">{{ title }}</h2>
      <button type="button" class="work-icon-button" aria-label="关闭" autofocus :disabled="busy" @click="close">
        <Icon name="x" />
      </button>
    </header>
    <slot name="tabs" />
    <div class="drawer-body" role="tabpanel" :aria-label="title"><slot /></div>
    <footer v-if="$slots.footer" class="drawer-footer"><slot name="footer" /></footer>
  </dialog>
</template>
