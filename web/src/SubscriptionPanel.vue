<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, shallowRef } from 'vue'
import { localTime } from './display'
import type { Endpoint } from './endpoints'
import { message } from './message'
import { errorMessage } from './organisations'
import { APIError, type SessionRequest } from './session'
import StatusSwitch from './StatusSwitch.vue'
import SubscriptionForm from './SubscriptionForm.vue'

interface Subscription {
  id: string
  endpoint_id: string
  event_types: string[]
  status: 'active' | 'disabled'
  created_at: string
  updated_at: string
}

const props = defineProps<{ collection: string; endpoint: Endpoint; writable: boolean; request: SessionRequest }>()
// 写入期间同步禁用抽屉关闭和标签切换，避免误以为取消界面即可撤销提交。
const busy = defineModel<boolean>('busy', { required: true })
// 父组件按端点 ID 挂载，离开详情时一并取消订阅请求。
const path = props.collection + '/' + encodeURIComponent(props.endpoint.id) + '/subscription'
const scope = new AbortController()
const current = shallowRef<Subscription | null>(null)
const loading = ref(true)
const loadError = ref('')
const editing = ref(false)
const formError = ref('')
const denied = ref(false)
const canWrite = computed(() => props.writable && !denied.value)

async function readSubscription(response: Response): Promise<Subscription | null> {
  const data = await response.json()
  if (data === null) return null
  if (data.endpoint_id !== props.endpoint.id || typeof data.id !== 'string' ||
    !Array.isArray(data.event_types) || !data.event_types.length || !data.event_types.every((type: unknown) => typeof type === 'string') ||
    !['active', 'disabled'].includes(data.status) || typeof data.created_at !== 'string' || typeof data.updated_at !== 'string') {
    throw new Error('订阅响应无效')
  }
  return data
}

async function load() {
  loading.value = true
  loadError.value = ''
  try {
    const data = await readSubscription(await props.request(path, { signal: scope.signal }))
    if (!scope.signal.aborted) current.value = data
  } catch (cause) {
    if (scope.signal.aborted || (cause instanceof APIError && cause.status === 401)) return
    loadError.value = cause instanceof APIError && cause.status === 404 ? '端点不存在或不可访问。' : errorMessage(cause)
  } finally {
    if (!scope.signal.aborted) loading.value = false
  }
}

function openForm() {
  formError.value = ''
  editing.value = true
}

async function save(body: { event_types: string[] } | { status: Subscription['status'] }) {
  if (!canWrite.value || busy.value || loading.value || loadError.value) return
  const creating = !current.value
  busy.value = true
  formError.value = ''
  try {
    const response = await props.request(path, { method: creating ? 'POST' : 'PATCH', body, signal: scope.signal })
    const data = await readSubscription(response)
    if (scope.signal.aborted) return
    if (!data) throw new Error('缺少订阅信息')
    current.value = data
    editing.value = false
    message.success(creating ? '订阅已创建。' : '订阅已更新。')
  } catch (cause) {
    if (scope.signal.aborted || (cause instanceof APIError && cause.status === 401)) return
    if (cause instanceof APIError && [403, 404, 409].includes(cause.status)) {
      editing.value = false
      if (cause.status === 403) denied.value = true
      if (cause.status === 409) message.info('此端点已有订阅，已重新加载。')
      else message.error(cause.status === 403 ? '无操作权限。' : '资源不存在或不可访问。')
      await load()
    } else if (editing.value) {
      formError.value = errorMessage(cause)
    } else {
      message.error(errorMessage(cause))
      await load()
    }
  } finally {
    busy.value = false
  }
}

onMounted(load)
onBeforeUnmount(() => scope.abort())
</script>

<template>
  <section class="subscription-panel" aria-labelledby="subscription-heading">
    <div class="endpoint-heading">
      <h3 id="subscription-heading">事件订阅</h3>
      <button v-if="canWrite && !loading && !loadError" type="button" :class="current ? 'secondary' : 'action'"
        :disabled="busy" aria-haspopup="dialog" @click="openForm">{{ current ? '编辑订阅' : '创建订阅' }}</button>
    </div>
    <p v-if="endpoint.status === 'disabled'" class="subscription-warning" role="status">端点已停用，当前订阅暂时无法参与事件投递。</p>
    <p v-if="loading" class="detail" role="status">正在加载订阅…</p>
    <div v-else-if="loadError" class="work-error">
      <p class="message error" role="alert">{{ loadError }}</p>
      <button class="secondary" type="button" @click="load">重新加载订阅</button>
    </div>
    <p v-else-if="!current" class="detail">尚未配置订阅</p>
    <dl v-else class="endpoint-metadata">
      <dt>事件类型</dt>
      <dd class="event-tags">
        <span v-for="type in current.event_types" :key="type" class="event-tag">{{ type === '*' ? '全部事件' : type }}</span>
      </dd>
      <dt>订阅状态</dt>
      <dd><StatusSwitch :status="current.status" label="订阅启用状态" :writable="canWrite" :busy="busy"
        @toggle="save({ status: current.status === 'active' ? 'disabled' : 'active' })" /></dd>
      <dt>创建时间</dt><dd><time :datetime="current.created_at">{{ localTime(current.created_at) }}</time></dd>
      <dt>更新时间</dt><dd><time :datetime="current.updated_at">{{ localTime(current.updated_at) }}</time></dd>
    </dl>
    <SubscriptionForm v-if="editing && canWrite" :initial="current?.event_types" :busy="busy" :error="formError"
      @save="save({ event_types: $event })" @cancel="editing = false" />
  </section>
</template>
