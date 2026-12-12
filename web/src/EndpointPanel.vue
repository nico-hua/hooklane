<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, shallowRef } from 'vue'
import EndpointForm from './EndpointForm.vue'
import StatusSwitch from './StatusSwitch.vue'
import SubscriptionPanel from './SubscriptionPanel.vue'
import FormDialog from './FormDialog.vue'
import { type Endpoint, type EndpointChanges } from './endpoints'
import { message } from './message'
import { errorMessage } from './organisations'
import { APIError, type SessionRequest } from './session'

const props = defineProps<{ collection: string; projectId: string; owner: boolean; request: SessionRequest }>()
const pageSize = 20
const scope = new AbortController()
let reading: AbortController | undefined
const rows = shallowRef<Endpoint[]>([])
const detail = shallowRef<Endpoint>()
const selected = ref('')
const page = ref(0)
const hasNext = ref(false)
const loading = ref(true)
const busy = ref(false)
const editing = ref(false)
const formError = ref('')
const disabling = shallowRef<Endpoint>()
const denied = ref(false)
const error = ref('')
const confirmDialog = ref<HTMLDialogElement>()
const writable = computed(() => props.owner && !denied.value)

function isEndpoint(value: Endpoint | null): value is Endpoint {
  return !!value && value.project_id === props.projectId && typeof value.id === 'string' && typeof value.name === 'string' &&
    typeof value.target_url === 'string' && typeof value.description === 'string' && typeof value.updated_at === 'string' &&
    typeof value.created_at === 'string' && (value.status === 'active' || value.status === 'disabled')
}

function problem(cause: unknown) {
  if (cause instanceof APIError) {
    if (cause.status === 403) return '无操作权限。'
    if (cause.status === 404) return '资源不存在或不可访问。'
    if (cause.status === 409 && cause.code === 'endpoint_name_taken') return '本项目已存在同名端点'
  }
  return errorMessage(cause)
}

async function read(id: string, index = page.value) {
  reading?.abort()
  reading = new AbortController()
  const signal = AbortSignal.any([reading.signal, scope.signal])
  selected.value = id
  page.value = index
  editing.value = false
  loading.value = true
  error.value = ''
  detail.value = undefined
  rows.value = []
  hasNext.value = false
  try {
    const suffix = id ? '/' + encodeURIComponent(id) : '?limit=' + (pageSize + 1) + '&offset=' + index * pageSize
    const res = await props.request(props.collection + suffix, { signal })
    const data = await res.json()
    if (signal.aborted) return
    if (id) {
      if (!isEndpoint(data) || data.id !== id) throw new Error()
      detail.value = data
    } else {
      if (!Array.isArray(data) || !data.every(isEndpoint)) throw new Error()
      rows.value = data.slice(0, pageSize)
      hasNext.value = data.length > pageSize
    }
  } catch (cause) {
    if (!signal.aborted && !(cause instanceof APIError && cause.status === 401)) error.value = problem(cause)
  } finally {
    if (!signal.aborted) loading.value = false
  }
}

async function save(changes: EndpointChanges, id = selected.value) {
  if (!writable.value || busy.value || loading.value || error.value || !Object.keys(changes).length) return
  formError.value = ''
  busy.value = true
  try {
    const response = await props.request(props.collection + (id ? '/' + encodeURIComponent(id) : ''), {
      method: id ? 'PATCH' : 'POST', body: changes, signal: scope.signal,
    })
    if (scope.signal.aborted) return
    if (changes.status) {
      const updated = await response.json()
      if (scope.signal.aborted) return
      if (!isEndpoint(updated) || updated.id !== id) throw new Error()
      if (selected.value === id) detail.value = updated
      else rows.value = rows.value.map(row => row.id === id ? updated : row)
      message.success(updated.status === 'active' ? '端点已启用。' : '端点已停用。')
      return
    }
    message.success(id ? '端点已更新。' : '端点已创建。')
    await read(selected.value, id ? page.value : 0)
  } catch (cause) {
    if (scope.signal.aborted || (cause instanceof APIError && cause.status === 401)) return
    if (cause instanceof APIError && cause.status === 404) {
      detail.value = undefined
      rows.value = []
      editing.value = false
      error.value = problem(cause)
    } else {
      if (editing.value && !(cause instanceof APIError && cause.status === 403)) formError.value = problem(cause)
      else message.error(problem(cause))
      if (cause instanceof APIError && cause.status === 403) {
        denied.value = true
        await read(selected.value)
      }
    }
  } finally {
    busy.value = false
  }
}

function disableEndpoint() {
  const target = disabling.value
  confirmDialog.value?.close()
  if (target) void save({ status: 'disabled' }, target.id)
}

function toggleStatus(endpoint: Endpoint) {
  if (endpoint.status === 'disabled') {
    void save({ status: 'active' }, endpoint.id)
  } else {
    disabling.value = endpoint
    confirmDialog.value?.showModal()
  }
}

function openForm() {
  formError.value = ''
  editing.value = true
}

function localTime(value: string) { return new Date(value).toLocaleString('zh-CN') }

onMounted(() => { void read('') })
onBeforeUnmount(() => {
  scope.abort()
  if (confirmDialog.value?.open) confirmDialog.value.close()
})
</script>

<template>
  <section class="work-panel endpoint-panel" aria-labelledby="endpoint-heading">
    <div class="endpoint-heading">
      <h2 id="endpoint-heading">端点</h2>
      <button v-if="selected" class="secondary" type="button" :disabled="busy" @click="read('')">返回端点列表</button>
      <button v-else-if="writable && !loading && !error" class="action" type="button" aria-haspopup="dialog" :disabled="busy" @click="openForm">创建端点</button>
    </div>
    <p v-if="loading" class="detail" role="status">正在加载端点…</p>
    <div v-else-if="error" class="work-error">
      <p class="message error" role="alert">{{ error }}</p>
      <button class="secondary" type="button" @click="read(selected)">重新加载端点</button>
    </div>
    <template v-else-if="detail">
      <h3>{{ detail.name }}</h3>
      <dl class="endpoint-metadata">
        <dt>端点 ID</dt><dd class="mono">{{ detail.id }}</dd>
        <dt>项目 ID</dt><dd class="mono">{{ detail.project_id }}</dd>
        <dt>目标 URL</dt><dd>{{ detail.target_url }}</dd>
        <dt>描述</dt><dd class="endpoint-description">{{ detail.description || '—' }}</dd>
        <dt>状态</dt>
        <dd><StatusSwitch :status="detail.status" :label="detail.name + ' 启用状态'" :writable="writable" :busy="busy" @toggle="toggleStatus(detail)" /></dd>
        <dt>创建时间</dt><dd><time :datetime="detail.created_at">{{ localTime(detail.created_at) }}</time></dd>
        <dt>更新时间</dt><dd><time :datetime="detail.updated_at">{{ localTime(detail.updated_at) }}</time></dd>
      </dl>
      <div v-if="writable" class="endpoint-actions">
        <button class="secondary" type="button" aria-haspopup="dialog" :disabled="busy" @click="openForm">编辑端点</button>
      </div>
      <SubscriptionPanel :key="detail.id" :endpoint="detail" :collection="collection" :writable="writable" :request="request" />
    </template>
    <template v-else>
      <template v-if="rows.length">
        <div class="endpoint-columns" aria-hidden="true"><span>端点名称</span><span>目标 URL</span><span>状态</span><span>更新时间</span></div>
        <ul class="endpoint-list" aria-label="端点列表">
          <li v-for="row in rows" :key="row.id">
            <button class="endpoint-name" type="button" :disabled="busy" @click="read(row.id)">{{ row.name }}</button>
            <span class="endpoint-url">{{ row.target_url }}</span>
            <StatusSwitch :status="row.status" :label="row.name + ' 启用状态'" :writable="writable" :busy="busy" @toggle="toggleStatus(row)" />
            <time :datetime="row.updated_at">{{ localTime(row.updated_at) }}</time>
          </li>
        </ul>
      </template>
      <p v-else class="detail">暂无端点</p>
      <nav v-if="page || hasNext" class="project-pages" aria-label="端点分页">
        <button class="secondary" type="button" :disabled="busy || !page" @click="read('', page - 1)">上一页</button>
        <span>第 {{ page + 1 }} 页</span>
        <button class="secondary" type="button" :disabled="busy || !hasNext" @click="read('', page + 1)">下一页</button>
      </nav>
    </template>
    <FormDialog v-if="writable && editing" :title="detail ? '编辑端点' : '创建端点'" :busy="busy" :error="formError" @cancel="editing = false">
      <EndpointForm :initial="detail" :busy="busy" @save="save" @cancel="editing = false" />
    </FormDialog>
    <dialog ref="confirmDialog" class="remove-dialog" aria-labelledby="disable-title" aria-describedby="disable-target" @close="disabling = undefined">
      <h2 id="disable-title">停用端点</h2>
      <p id="disable-target">确定停用「{{ disabling?.name }}」吗？停用后可以重新启用。</p>
      <div class="dialog-actions">
        <button class="secondary" autofocus type="button" @click="confirmDialog?.close()">取消</button>
        <button class="confirm-remove" type="button" @click="disableEndpoint">确认停用</button>
      </div>
    </dialog>
  </section>
</template>
