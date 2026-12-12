<script setup lang="ts">
import { computed, ref, useId } from 'vue'
import FormDialog from './FormDialog.vue'
import Icon from './Icon.vue'

const props = defineProps<{ initial?: string[]; busy: boolean; error: string }>()
const emit = defineEmits<{ save: [types: string[]]; cancel: [] }>()
const id = useId()
const field = ref<HTMLInputElement>()
const all = ref(props.initial?.[0] === '*')
const types = ref(all.value ? [] : [...(props.initial ?? [])])
const draft = ref('')
const value = computed(() => draft.value.replace(/^\p{White_Space}+|\p{White_Space}+$/gu, ''))
const invalid = computed(() => {
  if (all.value || !draft.value) return ''
  if (!value.value) return '事件类型不能为空。'
  if (types.value.includes(value.value)) return '已添加该事件类型。'
  if (value.value.includes('*') && (value.value !== '*' || types.value.length)) return '通配符 * 只能单独使用。'
  return ''
})

const selection = computed(() => {
  if (all.value) return ['*']
  // 保存时一并接收最后输入但尚未按回车的类型，避免静默丢失。
  return value.value ? [...types.value, value.value] : types.value
})
const changed = computed(() => selection.value.length !== props.initial?.length ||
  selection.value.some((type, index) => type !== props.initial?.[index]))
const valid = computed(() => !invalid.value && selection.value.length > 0 && changed.value)

function add() {
  if (props.busy || !value.value || invalid.value) return
  if (value.value === '*') all.value = true
  else types.value.push(value.value)
  draft.value = ''
  field.value?.focus()
}

function submit() {
  if (valid.value && !props.busy) emit('save', selection.value)
}
</script>

<template>
  <FormDialog :title="initial ? '编辑订阅' : '创建订阅'" :busy="busy" :error="error" @cancel="emit('cancel')">
    <form class="subscription-form" @submit.prevent="submit">
      <label class="all-events">
        <input v-model="all" type="checkbox" :disabled="busy">订阅全部事件
      </label>
      <template v-if="!all">
        <label :for="id">事件类型</label>
        <div class="event-editor">
          <span v-for="(type, index) in types" :key="type" class="event-tag">
            <span>{{ type }}</span>
            <button type="button" :aria-label="'移除 ' + type" :disabled="busy" @click="types.splice(index, 1)"><Icon name="x" /></button>
          </span>
          <input :id="id" ref="field" v-model="draft" :disabled="busy" placeholder="order.created" autocomplete="off"
            :aria-describedby="id + '-hint'" :aria-invalid="!!invalid" @keydown.enter.prevent="!$event.isComposing && add()">
          <button class="quiet" type="button" :disabled="busy || !value || !!invalid" @click="add">添加</button>
        </div>
        <small :id="id + '-hint'" :class="{ message: invalid, error: invalid }">{{ invalid || '按回车添加一个事件类型，名称区分大小写。' }}</small>
      </template>
      <div class="dialog-actions">
        <button class="secondary" type="button" :disabled="busy" @click="emit('cancel')">取消</button>
        <button class="action" :disabled="busy || !valid">保存订阅</button>
      </div>
    </form>
  </FormDialog>
</template>
