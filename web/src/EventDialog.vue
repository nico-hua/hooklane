<script setup lang="ts">
import { onBeforeUnmount, ref, useId } from 'vue'
import FormDialog from './FormDialog.vue'
import { eventError, formatData, validEventType } from './events'
import { message } from './message'
import { APIError, type SessionRequest } from './session'

const props = defineProps<{ collection: string; request: SessionRequest }>()
const emit = defineEmits<{ cancel: []; saved: [id: string] }>()
const id = useId()
const scope = new AbortController()
const eventType = ref('')
const key = ref<string>(crypto.randomUUID())
const data = ref('{}')
const busy = ref(false)
const error = ref('')
onBeforeUnmount(() => scope.abort())

function validData() {
  error.value = ''
  try {
    const parsed = JSON.parse(data.value)
    if (!parsed || Array.isArray(parsed) || typeof parsed !== 'object') error.value = '业务数据必须是 JSON 对象。'
  } catch {
    error.value = 'JSON 格式不正确，请检查业务数据。'
  }
  return !error.value
}

function format() {
  if (validData()) data.value = formatData(data.value)
}

async function submit() {
  if (busy.value) return
  const type = eventType.value.trim()
  const idempotencyKey = key.value.trim()
  if (!validEventType(type)) {
    error.value = '事件类型需要 1～100 个字符，不能包含星号。'
    return
  }
  if (!/^[\x20-\x7e]{1,255}$/.test(idempotencyKey)) {
    error.value = '幂等键需要 1～255 个可打印的 ASCII 字符。'
    return
  }
  const body = '{"event_type":' + JSON.stringify(type) + ',"data":' + data.value + '}'
  if (new TextEncoder().encode(body).length > 1024 * 1024) {
    error.value = '请求体不能超过 1 MiB。'
    return
  }
  if (!validData()) return
  busy.value = true
  try {
    const res = await props.request(props.collection, { method: 'POST', body, idempotencyKey, signal: scope.signal })
    const created = await res.json()
    if (scope.signal.aborted) return
    if (typeof created?.id !== 'string' || !created.id) throw new Error()
    message.success(res.status === 202 ? '事件已创建。' : '已找到相同事件，未重复创建。')
    emit('saved', created.id)
  } catch (cause) {
    // 响应丢失时服务端可能已提交，保留原有表单和幂等键供重试。
    if (!scope.signal.aborted && !(cause instanceof APIError && cause.status === 401)) error.value = eventError(cause)
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <FormDialog class="event-dialog" title="创建事件" :busy="busy" :error="error" @cancel="emit('cancel')">
    <form class="endpoint-form" @submit.prevent="submit">
      <label :for="id + '-type'">事件类型</label>
      <input :id="id + '-type'" v-model="eventType" autofocus required autocomplete="off" placeholder="order.paid" :disabled="busy">
      <div class="event-editor-heading">
        <label :for="id + '-data'">业务数据（JSON）</label>
        <button class="quiet" type="button" :disabled="busy" @click="format">格式化 JSON</button>
      </div>
      <textarea :id="id + '-data'" v-model="data" rows="8" required spellcheck="false" :disabled="busy"></textarea>
      <small>请输入 JSON 对象，整个请求体最多 1 MiB。</small>
      <label :for="id + '-key'">幂等键</label>
      <input :id="id + '-key'" v-model="key" required autocomplete="off" spellcheck="false" :disabled="busy">
      <small>重试时保留此键和原有内容，避免重复创建。</small>
      <div class="dialog-actions">
        <button class="secondary" type="button" :disabled="busy" @click="emit('cancel')">取消</button>
        <button class="action" :disabled="busy">{{ busy ? '正在提交…' : '提交事件' }}</button>
      </div>
    </form>
  </FormDialog>
</template>
