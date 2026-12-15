<script setup lang="ts">
import { nextTick, onDeactivated, ref } from 'vue'
import DeliveryDetail from './DeliveryDetail.vue'
import { deliveryStates, validSummary, type DeliverySummary } from './deliveries'
import Icon from './Icon.vue'
import Pagination from './Pagination.vue'
import { localTime } from './display'
import { eventError } from './events'
import type { SessionRequest } from './session'
import { usePagedList } from './usePagedList'

const props = defineProps<{ eventId: string; owner: boolean; projectPath: string; request: SessionRequest }>()

function list(query: URLSearchParams, signal: AbortSignal) {
  const path = props.projectPath + '/events/' + encodeURIComponent(props.eventId) + '/deliveries'
  return props.request(path + '?' + query, { signal })
}

const { viewport, rows, loading, error, page, pageSize, total, readPage } =
  usePagedList<DeliverySummary>(list, row => validSummary(row) && row.event_id === props.eventId, eventError)
const selected = ref('')
onDeactivated(() => { selected.value = '' })
const back = ref<HTMLButtonElement>()

async function openDelivery(id: string) {
  selected.value = id
  await nextTick()
  back.value?.focus()
}

async function returnToList() {
  const index = rows.value.findIndex(row => row.id === selected.value)
  selected.value = ''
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
      <DeliveryDetail :id="selected" :event-id="eventId" :project-path="projectPath" :owner="owner"
        :request="request" @changed="readPage()" />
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
            <span class="delivery-badge" :class="row.status">{{ deliveryStates[row.status] }}</span>
            <button class="row-action" type="button" @click="openDelivery(row.id)">详情</button>
          </li>
        </ul>
        <p v-else class="panel-state detail">暂无投递记录</p>
      </div>
      <Pagination label="投递" :page="page" :page-size="pageSize" :total="total" :disabled="loading" @change="readPage" />
    </template>
  </section>
</template>
