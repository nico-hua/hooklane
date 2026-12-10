<script setup lang="ts">
import { computed, onMounted, ref, useId } from 'vue'

const props = defineProps<{ rename?: boolean; busy: boolean }>()
const emit = defineEmits<{ save: [name: string]; cancel: [] }>()
const name = defineModel<string>({ required: true })
const field = ref<HTMLInputElement>()
const id = useId()
const normalized = computed(() => name.value.replace(/^\p{White_Space}+|\p{White_Space}+$/gu, ''))
const length = computed(() => Array.from(normalized.value).length)
const valid = computed(() => length.value > 0 && length.value <= 100)

onMounted(() => { if (props.rename) field.value?.focus() })

function submit() {
  if (!props.busy && valid.value) emit('save', normalized.value)
}
</script>

<template>
  <form class="project-name-form" @submit.prevent="submit" @keydown.esc="rename && !busy && emit('cancel')">
    <label :for="id">{{ rename ? '新项目名称' : '项目名称' }}</label>
    <div class="work-form-line">
      <input :id="id" ref="field" v-model="name" required autocomplete="off" :disabled="busy"
        :aria-invalid="length > 100" :aria-describedby="length > 100 ? id + '-hint' : undefined">
      <button class="action" :disabled="busy || !valid">{{ rename ? '保存名称' : '创建项目' }}</button>
      <button v-if="rename" class="secondary" type="button" :disabled="busy" @click="emit('cancel')">取消</button>
    </div>
    <small v-if="length > 100" :id="id + '-hint'" class="message error">项目名称最多 100 个字符。</small>
  </form>
</template>
