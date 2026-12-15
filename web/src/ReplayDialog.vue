<script setup lang="ts">
import { onBeforeUnmount, ref } from 'vue'
import FormDialog from './FormDialog.vue'
import type { Delivery } from './deliveries'
import { eventError } from './events'
import { message } from './message'
import { APIError, type SessionRequest } from './session'

const props = defineProps<{ delivery: Delivery; projectPath: string; request: SessionRequest }>()
const emit = defineEmits<{ cancel: []; changed: [] }>()
const busy = ref(false)
const scope = new AbortController()
onBeforeUnmount(() => scope.abort())

async function replay() {
  if (busy.value || props.delivery.status !== 'dead_letter') return
  busy.value = true
  try {
    const path = props.projectPath + '/deliveries/' + encodeURIComponent(props.delivery.id) + '/replay'
    const response = await props.request(path, {
      method: 'POST', body: { generation: props.delivery.generation }, signal: scope.signal,
    })
    if (scope.signal.aborted) return
    if (response.status !== 202) throw new Error()
    message.success('已加入投递队列')
  } catch (cause) {
    if (scope.signal.aborted || (cause instanceof APIError && cause.status === 401)) return
    if (cause instanceof APIError && cause.status === 409) message.error('投递状态或代次已变化，请查看最新记录。')
    else if (cause instanceof APIError && cause.status < 500) message.error(eventError(cause))
    else message.error('重放结果暂时无法确认，请先核对最新投递记录。')
  }
  // 请求可能已经提交，重新读取最新代次，禁止自动重复提交。
  emit('changed')
}
</script>

<template>
  <FormDialog title="确认重新投递？" :busy="busy" @cancel="emit('cancel')">
    <p>将向以下历史目标地址重新发送原始事件，并重置自动重试次数。</p>
    <div class="snapshot"><strong>目标地址</strong><span class="mono">{{ delivery.target_url }}</span></div>
    <p class="warning">接收方可能已经处理过该事件，请确认其支持幂等处理。</p>
    <div class="dialog-actions">
      <button type="button" class="secondary" autofocus :disabled="busy" @click="emit('cancel')">取消</button>
      <button type="button" class="action" :disabled="busy" @click="replay">{{ busy ? '正在提交…' : '确认重放' }}</button>
    </div>
  </FormDialog>
</template>

<style scoped>
p, .snapshot { font-size: .9rem; line-height: 1.65; }
.snapshot { margin-block: 14px; padding: 12px; background: #f3f6fb; border-radius: 8px; overflow-wrap: anywhere; }
.snapshot span { display: block; font-size: .86rem; }
p { text-wrap: balance; }
.warning { color: #965600; }
</style>
