<script setup lang="ts">
import { onDeactivated, ref } from 'vue'
import CopyValue from './CopyValue.vue'
import EventDeliveries from './EventDeliveries.vue'
import DetailDrawer from './DetailDrawer.vue'
import EventDialog from './EventDialog.vue'
import Icon from './Icon.vue'
import Pagination from './Pagination.vue'
import PanelTabs from './PanelTabs.vue'
import { copyText, localTime } from './display'
import { eventError, formatData, useEventDetail, validEventType } from './events'
import { message } from './message'
import type { SessionRequest } from './session'
import { usePagedList } from './usePagedList'

interface EventSummary {
  id: string
  project_id: string
  event_type: string
  matched_count: number
  created_at: string
  routed_at: string | null
}

interface EventDetail extends EventSummary {
  idempotency_key: string
  formattedData: string
}

const props = defineProps<{ projectPath: string; projectId: string; owner: boolean; request: SessionRequest }>()
const collection = props.projectPath + '/events'
const creating = ref(false)
const filter = ref('')
const appliedType = ref('')
const tab = ref('info')

function list(query: URLSearchParams, signal: AbortSignal) {
  if (appliedType.value) query.set('event_type', appliedType.value)
  return props.request(collection + '?' + query, { signal })
}

async function get(id: string, signal: AbortSignal): Promise<EventDetail> {
  const response = await props.request(collection + '/' + encodeURIComponent(id), { signal })
  const source = await response.text()
  const { data, ...item } = JSON.parse(source)
  if (!data || typeof data !== 'object' || Array.isArray(data) || typeof item.idempotency_key !== 'string') throw new Error()
  return { ...item, formattedData: formatData(source, true) }
}

function valid(row: EventSummary) {
  return row?.project_id === props.projectId && typeof row.id === 'string' && typeof row.event_type === 'string' &&
    Number.isInteger(row.matched_count) && typeof row.created_at === 'string'
}

const { viewport, rows, loading, error, page, pageSize, total, readPage } = usePagedList(list, valid, eventError)
const { selected, detail, detailError, readDetail, closeDetail } = useEventDetail<EventDetail>(get, valid)

function search(value: string) {
  const type = value.trim()
  if (type && !validEventType(type)) {
    message.error('事件类型最多 100 个字符，不能包含星号。')
    return
  }
  filter.value = appliedType.value = type
  void readPage(0)
}

function openEvent(id: string) {
  tab.value = 'info'
  void readDetail(id)
}

function saved(id: string) {
  creating.value = false
  search('')
  openEvent(id)
}

onDeactivated(() => {
  creating.value = false
  closeDetail()
})
</script>

<template>
  <section class="console-panel" aria-label="事件管理">
    <div class="panel-tools">
      <form class="event-filter" @submit.prevent="search(filter)">
        <input v-model="filter" aria-label="筛选事件类型" title="按事件类型精确筛选" placeholder="事件类型" type="search" :disabled="loading">
        <button class="secondary" :disabled="loading">筛选</button>
        <button class="quiet" type="button" :disabled="loading" @click="search('')">重置</button>
      </form>
      <button v-if="owner" class="action" type="button" aria-haspopup="dialog" :disabled="loading || !!error" @click="creating = true">
        <Icon name="plus" />创建事件
      </button>
    </div>
    <div class="data-columns event-grid" aria-hidden="true">
      <span>事件 ID</span><span>事件类型</span><span>匹配数量</span><span>创建时间</span><span>操作</span>
    </div>
    <div ref="viewport" class="data-viewport">
      <p v-if="loading" class="panel-state detail" role="status">正在加载事件…</p>
      <div v-else-if="error" class="panel-state work-error">
        <p class="message error" role="alert">{{ error }}</p>
        <button class="secondary" type="button" @click="readPage()">重新加载事件</button>
      </div>
      <ul v-else-if="rows.length" class="data-list" aria-label="事件列表">
        <li v-for="row in rows" :key="row.id" class="event-grid">
          <button class="data-link mono truncate" type="button" :title="row.id" :aria-label="row.id"
            aria-haspopup="dialog" @click="openEvent(row.id)">{{ row.id }}</button>
          <span class="event-tag truncate" :title="row.event_type">{{ row.event_type }}</span>
          <span class="event-matches" :class="{ empty: row.matched_count === 0 }">{{ row.matched_count }}</span>
          <time class="truncate" :datetime="row.created_at" :title="localTime(row.created_at)">{{ localTime(row.created_at) }}</time>
          <button class="row-action" type="button" aria-haspopup="dialog" @click="openEvent(row.id)">详情</button>
        </li>
      </ul>
      <p v-else class="panel-state detail">{{ appliedType ? '没有符合条件的事件' : '暂无事件' }}</p>
    </div>
    <Pagination label="事件" :page="page" :page-size="pageSize" :total="total" :disabled="loading" @change="readPage" />
    <EventDialog v-if="creating && owner" :collection="collection" :request="request" @cancel="creating = false" @saved="saved" />
    <DetailDrawer v-if="selected" title="事件详情" @close="closeDetail">
      <template #tabs>
        <PanelTabs v-model="tab" label="事件详情" :disabled="!detail" :items="[
          { value: 'info', label: '基本信息' },
          { value: 'data', label: '业务数据' },
          { value: 'deliveries', label: detail ? '投递记录（' + detail.matched_count + '）' : '投递记录' },
        ]" />
      </template>
      <div v-if="detailError" class="work-error">
        <p class="message error" role="alert">{{ detailError }}</p>
        <button class="secondary" type="button" @click="readDetail(selected)">重新加载事件</button>
      </div>
      <p v-else-if="!detail" class="detail" role="status">正在加载事件详情…</p>
      <template v-else>
        <dl v-if="tab === 'info'" class="endpoint-metadata">
          <dt>事件 ID</dt><dd><CopyValue label="事件 ID" :value="detail.id" /></dd>
          <dt>事件类型</dt><dd><span class="event-tag">{{ detail.event_type }}</span></dd>
          <dt>幂等键</dt><dd><CopyValue label="幂等键" :value="detail.idempotency_key" /></dd>
          <dt>匹配数量</dt><dd>{{ detail.matched_count }}</dd>
          <dt>创建时间</dt><dd><time :datetime="detail.created_at">{{ localTime(detail.created_at) }}</time></dd>
          <dt>路由时间</dt><dd><time v-if="detail.routed_at" :datetime="detail.routed_at">{{ localTime(detail.routed_at) }}</time><span v-else>—</span></dd>
        </dl>
        <div v-else-if="tab === 'data'" class="json-panel">
          <div class="json-toolbar">
            <span>JSON</span>
            <button class="secondary" type="button" @click="copyText(detail.formattedData, 'JSON')"><Icon name="copy" />复制 JSON</button>
          </div>
          <pre class="event-data mono" tabindex="0" aria-label="业务数据">{{ detail.formattedData }}</pre>
        </div>
        <!-- 首次切到投递记录时才请求，切换标签保留投递页码，关闭抽屉后释放。 -->
        <KeepAlive v-if="detail.matched_count">
          <EventDeliveries v-if="tab === 'deliveries'" :key="detail.id" :project-path="projectPath" :event-id="detail.id" :owner="owner" :request="request" />
        </KeepAlive>
        <p v-else-if="tab !== 'data'" class="detail">该事件未匹配到任何订阅</p>
      </template>
    </DetailDrawer>
  </section>
</template>
