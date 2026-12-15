<script setup lang="ts">
import { onActivated, onBeforeUnmount, onDeactivated, ref, shallowRef } from 'vue'
import DeliveryDetail from './DeliveryDetail.vue'
import DetailDrawer from './DetailDrawer.vue'
import Icon from './Icon.vue'
import Pagination from './Pagination.vue'
import ReplayDialog from './ReplayDialog.vue'
import { deliveryStates, validDelivery, type Delivery } from './deliveries'
import { localTime } from './display'
import type { Endpoint } from './endpoints'
import { eventError, validEventType } from './events'
import { message } from './message'
import { APIError, type SessionRequest } from './session'
import { readTotal, usePagedList } from './usePagedList'

const props = defineProps<{ projectPath: string; projectId: string; owner: boolean; request: SessionRequest }>()
const selected = ref('')
const replay = shallowRef<Delivery>()
const status = ref<Delivery['status'] | ''>('')
const endpoint = ref('')
const eventType = ref('')
const applied = ref({ status: '', endpoint: '', eventType: '' })
const endpoints = shallowRef<Endpoint[]>([])
const endpointError = ref(false)
const fetching = ref(false)
let reading: AbortController | undefined

// 端点选项按 API 的分页上限分批加载。翻页期间保留上次完整的下拉列表。
async function loadEndpoints() {
  reading?.abort()
  reading = new AbortController()
  const { signal } = reading
  fetching.value = true
  endpointError.value = false
  try {
    const options: Endpoint[] = []
    let count = 0
    do {
      const response = await props.request(props.projectPath + '/endpoints?limit=100&offset=' + options.length, { signal })
      const items = await response.json()
      if (signal.aborted) return
      if (!Array.isArray(items) || !items.every((item: Endpoint) => item?.project_id === props.projectId &&
        typeof item.id === 'string' && typeof item.name === 'string')) throw new Error()
      if (!options.length) count = readTotal(response)
      if (!items.length) break
      options.push(...items)
    } while (options.length < count)
    endpoints.value = [...new Map(options.map(item => [item.id, item])).values()]
  } catch (cause) {
    if (!signal.aborted && !(cause instanceof APIError && cause.status === 401)) endpointError.value = true
  } finally {
    if (!signal.aborted) fetching.value = false
  }
}

function list(query: URLSearchParams, signal: AbortSignal) {
  const f = applied.value
  if (f.status) query.set('status', f.status)
  if (f.endpoint) query.set('endpoint_id', f.endpoint)
  if (f.eventType) query.set('event_type', f.eventType)
  return props.request(props.projectPath + '/deliveries?' + query, { signal })
}

const { viewport, rows, loading, error, page, pageSize, total, readPage } = usePagedList(list, validDelivery, eventError)

function search() {
  const type = eventType.value.trim()
  if (type && !validEventType(type)) {
    message.error('事件类型最多 100 个字符，不能包含星号。')
    return
  }
  eventType.value = type
  applied.value = { status: status.value, endpoint: endpoint.value, eventType: type }
  void readPage(0)
}

function reset() {
  status.value = ''
  endpoint.value = ''
  eventType.value = ''
  search()
}

function toggleDead() {
  status.value = applied.value.status === 'dead_letter' ? '' : 'dead_letter'
  search()
}

function refresh() {
  void loadEndpoints()
  void readPage()
}

function changed() {
  replay.value = undefined
  void readPage()
}

onActivated(refresh)
onDeactivated(() => {
  reading?.abort()
  selected.value = ''
  replay.value = undefined
})
onBeforeUnmount(() => reading?.abort())
</script>

<template>
  <section class="console-panel" aria-label="项目投递">
    <form class="delivery-tools" @submit.prevent="search">
      <select v-model="status" aria-label="投递状态" :disabled="loading">
        <option value="">全部状态</option>
        <option v-for="(label, value) in deliveryStates" :key="value" :value="value">{{ label }}</option>
      </select>
      <select v-model="endpoint" aria-label="筛选端点" :disabled="loading || fetching">
        <option value="">{{ endpointError ? '端点加载失败，请刷新' : fetching ? '正在加载端点…' : '全部端点' }}</option>
        <option v-for="item in endpoints" :key="item.id" :value="item.id">{{ item.name }}</option>
      </select>
      <input v-model="eventType" type="search" aria-label="筛选事件类型" placeholder="事件类型" title="按事件类型精确筛选" :disabled="loading">
      <button class="secondary" :disabled="loading">筛选</button>
      <button type="button" class="quiet" :disabled="loading" @click="reset">重置</button>
      <button type="button" class="secondary dead-filter" :aria-pressed="applied.status === 'dead_letter'" :disabled="loading" @click="toggleDead">
        <Icon name="alert" />只看死信
      </button>
      <button type="button" class="secondary" aria-label="刷新投递列表" title="刷新投递列表" :disabled="loading || fetching" @click="refresh">
        <Icon name="refresh" />
      </button>
    </form>
    <div class="data-columns project-deliveries" :class="{ owner }" aria-hidden="true">
      <span>事件类型</span><span>端点名称</span><span>投递状态</span><span>重试次数</span><span>创建时间</span><span>操作</span>
    </div>
    <div ref="viewport" class="data-viewport">
      <p v-if="loading" class="panel-state detail" role="status">正在加载投递记录…</p>
      <div v-else-if="error" class="panel-state work-error">
        <p class="message error" role="alert">{{ error }}</p>
        <button class="secondary" type="button" @click="readPage()">重新加载投递记录</button>
      </div>
      <ul v-else-if="rows.length" class="data-list" aria-label="投递列表">
        <li v-for="row in rows" :key="row.id" class="project-deliveries" :class="{ owner }">
          <div class="event-cell">
            <button type="button" class="data-link truncate" :title="row.event_type" aria-haspopup="dialog" @click="selected = row.id">{{ row.event_type }}</button>
            <span class="mono" :title="'投递 ID · ' + row.id">{{ row.id.slice(0, 8) }}</span>
          </div>
          <span class="target truncate" :title="row.endpoint_name">{{ row.endpoint_name }}</span>
          <span class="delivery-badge" :class="row.status">{{ deliveryStates[row.status] }}</span>
          <span class="retries">{{ row.retry_count }}</span>
          <time :datetime="row.created_at">{{ localTime(row.created_at) }}</time>
          <div class="actions">
            <button type="button" class="row-action" aria-haspopup="dialog" @click="selected = row.id">详情</button>
            <button v-if="owner && row.status === 'dead_letter'" type="button" class="row-action" aria-haspopup="dialog"
              @click="replay = row">重新投递</button>
          </div>
        </li>
      </ul>
      <p v-else class="panel-state detail">{{ applied.status || applied.endpoint || applied.eventType ? '没有符合条件的投递' : '暂无投递记录' }}</p>
    </div>
    <Pagination label="投递" :page="page" :page-size="pageSize" :total="total" :disabled="loading" @change="readPage" />
    <DetailDrawer v-if="selected" title="投递详情" @close="selected = ''">
      <DeliveryDetail :key="selected" :id="selected" :project-path="projectPath" :request="request" :owner="owner" @changed="changed" />
    </DetailDrawer>
    <ReplayDialog v-if="owner && replay" :delivery="replay" :project-path="projectPath" :request="request" @cancel="replay = undefined" @changed="changed" />
  </section>
</template>

<style scoped>
.delivery-tools {
  display: grid;
  grid-template-columns: 128px minmax(116px, 220px) minmax(112px, 260px) auto auto 1fr auto;
  align-items: center;
  gap: 10px;
  padding-block: 16px;
}
.delivery-tools :is(input, select, button) { min-width: 0; height: 38px; padding: 0 12px; font-size: .88rem; }
.delivery-tools select { color: var(--text); border: 1px solid #bccbe0; border-radius: 8px; background: white; text-overflow: ellipsis; }
.dead-filter { justify-self: end; color: var(--danger); white-space: nowrap; }
.dead-filter[aria-pressed=true], .dead-filter:hover:enabled { border-color: #efb7bb; background: #fff1f1; color: #a62436; }
.project-deliveries { grid-template-columns: minmax(0, 1.25fr) minmax(0, 1fr) 100px 86px 164px 46px; }
.project-deliveries.owner { grid-template-columns: minmax(0, 1.25fr) minmax(0, 1fr) 100px 86px 164px 112px; }
.event-cell { display: flex; align-items: center; gap: 10px; min-width: 0; }
.event-cell span { font-size: .75rem; color: var(--muted); }
.retries { font-variant-numeric: tabular-nums; }
.actions { justify-self: end; display: flex; gap: 10px; }
@media (min-width: 741px) and (max-width: 1050px) {
  .event-cell { display: grid; gap: 1px; }
  .event-cell button { padding: 0; }
}
@media (max-width: 940px) {
  .delivery-tools { gap: 6px; grid-template-columns: 100px minmax(100px, 1fr) minmax(100px, 1fr) auto auto auto auto; }
  .delivery-tools :is(input, select, button) { padding-inline: 8px; }
  .project-deliveries, .project-deliveries.owner { grid-template-columns: minmax(0, 1fr) minmax(0, 1fr) 78px 60px 146px 106px; gap: 8px; }
}
@media (max-width: 740px) {
  .console-panel { --row-height: 90px; }
  .delivery-tools { grid-template-columns: 1fr 1fr auto auto; padding-block: 9px; }
  .delivery-tools :is(input, select, button) { font-size: .8rem; height: 34px; padding-inline: 6px; }
  .delivery-tools input { grid-area: 2 / 1 / 3 / 3; }
  .delivery-tools button[type=button].quiet { grid-area: 2 / 4; }
  .delivery-tools .dead-filter svg { display: none; }
  .delivery-tools .dead-filter { grid-area: 1 / 3; }
  .delivery-tools button:last-child { grid-area: 1 / 4; }
  .project-deliveries, .project-deliveries.owner { grid-template-columns: minmax(0, 1fr) auto; grid-template-rows: repeat(3, 1fr); gap: 0 8px; padding-inline: 4px; }
  .target { grid-area: 2 / 1; }
  .delivery-badge { grid-area: 1 / 2; justify-self: end; }
  .retries { grid-area: 2 / 2; justify-self: end; font-size: .78rem; color: var(--muted); }
  .retries::before { content: "重试 "; }
  .actions { grid-area: 3 / 2; }
  .actions .row-action { padding-block: 4px; }
  .project-deliveries time { font-size: .73rem; }
}
@media (max-width: 380px) {
  .event-cell span { display: none; }
}
</style>
