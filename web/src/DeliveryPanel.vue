<script setup lang="ts">
import { nextTick, ref } from 'vue'
import CopyValue from './CopyValue.vue'
import Icon from './Icon.vue'
import Pagination from './Pagination.vue'
import { localTime } from './display'
import { eventError, useEventDetail } from './events'
import type { SessionRequest } from './session'
import { usePagedList } from './usePagedList'

interface Delivery {
  id: string
  event_id: string
  endpoint_name: string
  subscription_id: string
  target_url: string
  status: string
  created_at: string
}

const props = defineProps<{ eventId: string; projectPath: string; request: SessionRequest }>()

function list(query: URLSearchParams, signal: AbortSignal) {
  const path = props.projectPath + '/events/' + encodeURIComponent(props.eventId) + '/deliveries'
  return props.request(path + '?' + query, { signal })
}

async function get(id: string, signal: AbortSignal): Promise<Delivery> {
  const response = await props.request(props.projectPath + '/deliveries/' + encodeURIComponent(id), { signal })
  return response.json()
}

function valid(row: Delivery) {
  return row?.event_id === props.eventId && typeof row.id === 'string' && typeof row.endpoint_name === 'string' &&
    typeof row.subscription_id === 'string' && typeof row.target_url === 'string' &&
    typeof row.status === 'string' && typeof row.created_at === 'string'
}

function statusLabel(status: string) {
  return status === 'pending' ? '等待投递' : status
}

const { viewport, rows, loading, error, page, pageSize, total, readPage } = usePagedList(list, valid, eventError)
const { selected, detail, detailError, readDetail, closeDetail } = useEventDetail(get, valid)
const back = ref<HTMLButtonElement>()

async function openDelivery(id: string) {
  void readDetail(id)
  await nextTick()
  back.value?.focus()
}

async function returnToList() {
  const index = rows.value.findIndex(row => row.id === selected.value)
  closeDetail()
  await nextTick()
  viewport.value?.querySelectorAll<HTMLButtonElement>('.data-link')[index]?.focus()
}
</script>

<template>
  <section :class="selected ? 'delivery-detail' : 'console-panel delivery-panel'" aria-label="投递记录">
    <template v-if="selected">
      <div class="endpoint-heading">
        <h3>投递详情</h3>
        <button ref="back" class="secondary" type="button" @click="returnToList"><Icon name="arrow-left" />返回投递列表</button>
      </div>
      <div v-if="detailError" class="work-error">
        <p class="message error" role="alert">{{ detailError }}</p>
        <button class="secondary" type="button" @click="readDetail(selected)">重新加载投递记录</button>
      </div>
      <p v-else-if="!detail" class="detail" role="status">正在加载投递详情…</p>
      <dl v-else class="endpoint-metadata">
        <dt>投递 ID</dt><dd><CopyValue label="投递 ID" :value="detail.id" /></dd>
        <dt>事件 ID</dt><dd><CopyValue label="事件 ID" :value="detail.event_id" /></dd>
        <dt>端点名称</dt><dd>{{ detail.endpoint_name }}</dd>
        <dt>订阅 ID</dt><dd><CopyValue label="订阅 ID" :value="detail.subscription_id" /></dd>
        <dt>目标地址快照</dt><dd><CopyValue label="目标地址快照" :value="detail.target_url" /></dd>
        <dt>投递状态</dt><dd><span class="endpoint-status">{{ statusLabel(detail.status) }}</span></dd>
        <dt>创建时间</dt><dd><time :datetime="detail.created_at">{{ localTime(detail.created_at) }}</time></dd>
      </dl>
    </template>
    <template v-else>
      <div class="data-columns delivery-grid" aria-hidden="true">
        <span>端点名称</span><span>状态</span><span>操作</span>
      </div>
      <div ref="viewport" class="data-viewport">
        <p v-if="loading" class="panel-state detail" role="status">正在加载投递记录…</p>
        <div v-else-if="error" class="panel-state work-error">
          <p class="message error" role="alert">{{ error }}</p>
          <button class="secondary" type="button" @click="readPage()">重新加载投递记录</button>
        </div>
        <ul v-else-if="rows.length" class="data-list" aria-label="投递列表">
          <li v-for="row in rows" :key="row.id" class="delivery-grid">
            <div class="delivery-target">
              <button class="data-link truncate" type="button" :title="row.endpoint_name" @click="openDelivery(row.id)">{{ row.endpoint_name }}</button>
              <div class="detail truncate" :title="row.target_url + '\n订阅 ID · ' + row.subscription_id + '\n创建时间 · ' + localTime(row.created_at)">{{ row.target_url }}</div>
            </div>
            <span class="endpoint-status">{{ statusLabel(row.status) }}</span>
            <button class="row-action" type="button" @click="openDelivery(row.id)">详情</button>
          </li>
        </ul>
        <p v-else class="panel-state detail">暂无投递记录</p>
      </div>
      <Pagination label="投递" :page="page" :page-size="pageSize" :total="total" :disabled="loading" @change="readPage" />
    </template>
  </section>
</template>
