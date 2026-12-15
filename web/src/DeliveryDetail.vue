<script setup lang="ts">
import { onMounted, ref } from 'vue'
import AttemptTimeline from './AttemptTimeline.vue'
import CopyValue from './CopyValue.vue'
import Icon from './Icon.vue'
import ReplayDialog from './ReplayDialog.vue'
import { deliveryStates, validDelivery, type Delivery } from './deliveries'
import { localTime } from './display'
import { useEventDetail } from './events'
import type { SessionRequest } from './session'

const props = defineProps<{ id: string; projectPath: string; eventId?: string; owner: boolean; request: SessionRequest }>()
const emit = defineEmits<{ changed: [] }>()
const path = props.projectPath + '/deliveries/' + encodeURIComponent(props.id)
const confirming = ref(false)
const { detail, detailError, readDetail } = useEventDetail<Delivery>(
  async (_id, signal) => (await props.request(path, { signal })).json(),
  row => validDelivery(row) && (!props.eventId || row.event_id === props.eventId),
)

function refresh() {
  confirming.value = false
  void readDetail(props.id)
  emit('changed')
}

onMounted(() => { void readDetail(props.id) })
</script>

<template>
  <div v-if="detailError" class="work-error">
    <p class="message error" role="alert">{{ detailError }}</p>
    <button class="secondary" type="button" @click="refresh">重新加载投递记录</button>
  </div>
  <p v-else-if="!detail" class="detail" role="status">正在加载投递详情…</p>
  <template v-else>
    <div class="delivery-overview">
      <span class="delivery-badge" :class="detail.status">{{ deliveryStates[detail.status] }}</span>
      <button type="button" class="work-icon-button" aria-label="刷新投递详情" title="刷新投递详情" @click="refresh"><Icon name="refresh" /></button>
      <button v-if="owner && detail.status === 'dead_letter'" type="button" class="action" aria-haspopup="dialog" @click="confirming = true">重新投递</button>
    </div>
    <dl class="endpoint-metadata delivery-metadata">
      <dt>事件类型</dt><dd><span class="event-tag">{{ detail.event_type }}</span></dd>
      <dt>端点名称</dt><dd>{{ detail.endpoint_name }}</dd>
      <dt>目标地址快照</dt><dd><CopyValue label="目标地址快照" :value="detail.target_url" /></dd>
      <dt>投递 ID</dt><dd><CopyValue label="投递 ID" :value="detail.id" /></dd>
      <dt>事件 ID</dt><dd><CopyValue label="事件 ID" :value="detail.event_id" /></dd>
      <dt>订阅 ID</dt><dd><CopyValue label="订阅 ID" :value="detail.subscription_id" /></dd>
      <dt>调度代次</dt><dd>{{ detail.generation }}</dd>
      <dt>自动重试次数</dt><dd>{{ detail.retry_count }}</dd>
      <dt>下次重试时间</dt><dd>{{ detail.next_retry_at ? localTime(detail.next_retry_at) : '—' }}</dd>
      <dt>创建时间</dt><dd>{{ localTime(detail.created_at) }}</dd>
      <dt>更新时间</dt><dd>{{ localTime(detail.updated_at) }}</dd>
    </dl>
    <AttemptTimeline :path="path" :delivery-id="detail.id" :request="request" />
    <ReplayDialog v-if="confirming && owner && detail.status === 'dead_letter'" :delivery="detail" :project-path="projectPath"
      :request="request" @cancel="confirming = false" @changed="refresh" />
  </template>
</template>

<style scoped>
.delivery-overview { display: flex; align-items: center; gap: 12px; margin: 0 0 10px; }
.delivery-overview .work-icon-button { margin-left: auto; }
.delivery-metadata dt, .delivery-metadata dd { padding-block: 8px; }
</style>
