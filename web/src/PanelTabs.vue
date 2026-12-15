<script setup lang="ts">
import Icon from './Icon.vue'

const props = defineProps<{
  label: string
  items: ReadonlyArray<{ value: string; label: string; icon?: 'endpoint' | 'bolt' | 'delivery' | 'key' }>
  disabled?: boolean
  controls?: string
}>()
const current = defineModel<string>({ required: true })

function move(event: KeyboardEvent, index: number) {
  const last = props.items.length - 1
  let next: number
  switch (event.key) {
    case 'ArrowRight': next = index === last ? 0 : index + 1; break
    case 'ArrowLeft': next = index === 0 ? last : index - 1; break
    case 'Home': next = 0; break
    case 'End': next = last; break
    default: return
  }
  event.preventDefault()
  const button = event.currentTarget as HTMLButtonElement
  button.parentElement?.querySelectorAll('button')[next]?.focus()
  current.value = props.items[next].value
}
</script>

<template>
  <div class="panel-tabs" role="tablist" :aria-label="label">
    <button v-for="(item, index) in items" :key="item.value" type="button" role="tab"
      :aria-selected="current === item.value" :tabindex="current === item.value ? 0 : -1"
      :aria-controls="controls" :disabled="disabled" @keydown="move($event, index)" @click="current = item.value">
      <Icon v-if="item.icon" :name="item.icon" />{{ item.label }}
    </button>
  </div>
</template>
