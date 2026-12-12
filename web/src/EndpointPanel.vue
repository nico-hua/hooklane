<script setup lang="ts">
import { computed, onBeforeUnmount, onDeactivated, ref, shallowRef } from 'vue'
import CopyValue from './CopyValue.vue'
import DetailDrawer from './DetailDrawer.vue'
import EndpointForm from './EndpointForm.vue'
import FormDialog from './FormDialog.vue'
import Icon from './Icon.vue'
import Pagination from './Pagination.vue'
import PanelTabs from './PanelTabs.vue'
import StatusSwitch from './StatusSwitch.vue'
import SubscriptionPanel from './SubscriptionPanel.vue'
import { localTime } from './display'
import { type Endpoint, type EndpointChanges } from './endpoints'
import { message } from './message'
import { errorMessage } from './organisations'
import { APIError, type SessionRequest } from './session'
import { usePagedList } from './usePagedList'

const props = defineProps<{ collection: string; projectId: string; owner: boolean; request: SessionRequest }>()
const scope = new AbortController()
let reading: AbortController | undefined
const detail = shallowRef<Endpoint>()
const detailError = ref('')
const selected = ref('')
const tab = ref('info')
const tabs = [{ value: 'info', label: '基本信息' }, { value: 'subscription', label: '事件订阅' }]
const busy = ref(false)
const editing = ref(false)
const formError = ref('')
const disabling = shallowRef<Endpoint>()
const denied = ref(false)
const confirmDialog = ref<HTMLDialogElement>()
const writable = computed(() => props.owner && !denied.value)
const { viewport, rows, loading, error, page, pageSize, total, readPage } = usePagedList<Endpoint>(list, isEndpoint, problem)

function list(query: URLSearchParams, signal: AbortSignal) {
  return props.request(props.collection + '?' + query, { signal })
}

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

// 列表按创建时间排序，编辑、启停和重新读取详情都无需重排或跳页。
function syncEndpoint(data: Endpoint, id: string) {
  if (!isEndpoint(data) || data.id !== id) throw new Error('端点响应无效')
  if (selected.value === id) detail.value = data
  rows.value = rows.value.map(row => row.id === id ? data : row)
}

async function openDetail(id: string) {
  reading?.abort()
  reading = new AbortController()
  const { signal } = reading
  selected.value = id
  tab.value = 'info'
  detailError.value = ''
  detail.value = undefined
  try {
    const res = await props.request(props.collection + '/' + encodeURIComponent(id), { signal })
    const data = await res.json()
    if (!signal.aborted) syncEndpoint(data, id)
  } catch (cause) {
    if (!signal.aborted && !(cause instanceof APIError && cause.status === 401)) detailError.value = problem(cause)
  }
}

function closeDetail() {
  reading?.abort()
  selected.value = ''
  detail.value = undefined
}

async function save(changes: EndpointChanges, id = selected.value) {
  if (!writable.value || busy.value || !Object.keys(changes).length) return
  formError.value = ''
  busy.value = true
  try {
    const response = await props.request(props.collection + (id ? '/' + encodeURIComponent(id) : ''), {
      method: id ? 'PATCH' : 'POST', body: changes, signal: scope.signal,
    })
    if (scope.signal.aborted) return
    if (!id) {
      editing.value = false
      message.success('端点已创建。')
      await readPage(0)
      return
    }
    const updated = await response.json()
    if (scope.signal.aborted) return
    syncEndpoint(updated, id)
    editing.value = false
    if (changes.status) message.success(updated.status === 'active' ? '端点已启用。' : '端点已停用。')
    else message.success('端点已更新。')
    // 窗口缩放可能刚好触发了分页请求，防止旧列表覆盖保存结果。
    if (loading.value) await readPage(page.value)
  } catch (cause) {
    if (scope.signal.aborted || (cause instanceof APIError && cause.status === 401)) return
    if (cause instanceof APIError && cause.status === 404) {
      editing.value = false
      if (selected.value) {
        detail.value = undefined
        detailError.value = problem(cause)
      } else {
        rows.value = []
        total.value = 0
        error.value = problem(cause)
      }
    } else if (cause instanceof APIError && cause.status === 403) {
      denied.value = true
      editing.value = false
      message.error(problem(cause))
      if (selected.value) await openDetail(selected.value)
      else await readPage()
    } else if (editing.value) formError.value = problem(cause)
    else message.error(problem(cause))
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

// 浏览器前进、后退也能切换主标签，不能让隐藏的原生对话框占用焦点。
onDeactivated(() => {
  editing.value = false
  confirmDialog.value?.close()
  closeDetail()
})
onBeforeUnmount(() => {
  reading?.abort()
  scope.abort()
  if (confirmDialog.value?.open) confirmDialog.value.close()
})
</script>

<template>
  <section class="console-panel" aria-label="端点管理">
    <div class="panel-tools">
      <h2>端点列表</h2>
      <button v-if="writable" class="action" type="button" aria-haspopup="dialog"
        :disabled="busy || loading || !!error" @click="openForm"><Icon name="plus" />创建端点</button>
    </div>
    <div class="data-columns endpoint-grid" aria-hidden="true">
      <span>端点名称</span><span>目标 URL</span><span>状态</span><span>更新时间</span><span>操作</span>
    </div>
    <div ref="viewport" class="data-viewport">
      <p v-if="loading" class="panel-state" role="status">正在加载端点…</p>
      <div v-else-if="error" class="panel-state">
        <p class="message error" role="alert">{{ error }}</p>
        <button class="secondary" type="button" @click="readPage()">重新加载端点</button>
      </div>
      <ul v-else-if="rows.length" class="data-list" aria-label="端点列表">
        <li v-for="row in rows" :key="row.id" class="endpoint-grid">
          <button class="data-link truncate" type="button" :title="row.name" aria-haspopup="dialog"
            :disabled="busy" @click="openDetail(row.id)">{{ row.name }}</button>
          <span class="truncate" :title="row.target_url">{{ row.target_url }}</span>
          <StatusSwitch :status="row.status" :label="row.name + ' 启用状态'" :writable="writable" :busy="busy" @toggle="toggleStatus(row)" />
          <time class="truncate" :datetime="row.updated_at" :title="localTime(row.updated_at)">{{ localTime(row.updated_at) }}</time>
          <button class="row-action" type="button" aria-haspopup="dialog" :disabled="busy" @click="openDetail(row.id)">详情</button>
        </li>
      </ul>
      <p v-else class="panel-state">暂无端点</p>
    </div>
    <Pagination label="端点" :page="page" :page-size="pageSize" :total="total" :disabled="busy || loading" @change="readPage" />

    <DetailDrawer v-if="selected" title="端点详情" :busy="busy" @close="closeDetail">
      <template v-if="detail" #tabs>
        <PanelTabs v-model="tab" label="端点详情" :items="tabs" :disabled="busy" />
      </template>
      <div v-if="detailError" class="panel-state">
        <p class="message error" role="alert">{{ detailError }}</p>
        <button class="secondary" type="button" @click="openDetail(selected)">重新加载端点</button>
      </div>
      <p v-else-if="!detail" class="panel-state" role="status">正在加载端点详情…</p>
      <template v-else>
        <dl v-if="tab === 'info'" class="endpoint-metadata">
          <dt>端点名称</dt><dd>{{ detail.name }}</dd>
          <dt>端点 ID</dt><dd><CopyValue label="端点 ID" :value="detail.id" /></dd>
          <dt>项目 ID</dt><dd><CopyValue label="项目 ID" :value="detail.project_id" /></dd>
          <dt>目标 URL</dt><dd><CopyValue label="目标 URL" :value="detail.target_url" /></dd>
          <dt>描述</dt><dd class="endpoint-description">{{ detail.description || '—' }}</dd>
          <dt>状态</dt>
          <dd><StatusSwitch :status="detail.status" :label="detail.name + ' 启用状态'" :writable="writable" :busy="busy" @toggle="toggleStatus(detail)" /></dd>
          <dt>创建时间</dt><dd><time :datetime="detail.created_at">{{ localTime(detail.created_at) }}</time></dd>
          <dt>更新时间</dt><dd><time :datetime="detail.updated_at">{{ localTime(detail.updated_at) }}</time></dd>
        </dl>
        <!-- 首次查看订阅时才请求，切回基本信息保留订阅，关闭抽屉时一并释放。 -->
        <KeepAlive>
          <SubscriptionPanel v-if="tab === 'subscription'" :key="detail.id" v-model:busy="busy"
            :endpoint="detail" :collection="collection" :writable="writable" :request="request" />
        </KeepAlive>
      </template>
      <template v-if="detail && writable && tab === 'info'" #footer>
        <button class="action" type="button" aria-haspopup="dialog" :disabled="busy" @click="openForm">编辑端点</button>
      </template>
    </DetailDrawer>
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
