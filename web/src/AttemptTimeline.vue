<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref, shallowRef } from 'vue'
import Pagination from './Pagination.vue'
import { attemptStates, type Attempt } from './deliveries'
import { localTime } from './display'
import { eventError } from './events'
import { APIError, type SessionRequest } from './session'
import { readTotal } from './usePagedList'

const props = defineProps<{ deliveryId: string; path: string; request: SessionRequest }>()
const rows = shallowRef<Attempt[]>([])
const loading = ref(true)
const error = ref('')
const page = ref(0)
const total = ref(0)
const pageSize = 5
const heading = ref<HTMLElement>()
let reading: AbortController | undefined

async function load(index = page.value) {
  reading?.abort()
  reading = new AbortController()
  const { signal } = reading
  error.value = ''
  loading.value = true
  if (index !== page.value) heading.value?.scrollIntoView({ block: 'start' })
  page.value = index
  try {
    const response = await props.request(props.path + '/attempts?limit=' + pageSize + '&offset=' + index * pageSize, { signal })
    const items = await response.json()
    if (signal.aborted) return
    if (!Array.isArray(items) || !items.every((a: Attempt) => a?.delivery_id === props.deliveryId &&
      Number.isInteger(a.attempt_number) && Object.hasOwn(attemptStates, a.status))) throw new Error()
    total.value = readTotal(response)
    rows.value = items
  } catch (cause) {
    if (!signal.aborted && !(cause instanceof APIError && cause.status === 401)) error.value = eventError(cause)
  } finally {
    if (!signal.aborted) loading.value = false
  }
}

function outcome(item: Attempt) {
  if (item.http_status_code !== null) return 'HTTP ' + item.http_status_code
  if (item.error_message === 'timeout') return '请求超时'
  if (item.status === 'processing') return '等待响应'
  return '无响应码'
}

onMounted(() => { void load() })
onBeforeUnmount(() => reading?.abort())
</script>

<template>
  <section class="attempts" aria-label="投递尝试">
    <h3 ref="heading">投递尝试 <span v-if="!loading && !error">{{ total }}</span></h3>
    <p v-if="loading" role="status" class="detail">正在加载投递尝试…</p>
    <div v-else-if="error" class="work-error">
      <p class="message error" role="alert">{{ error }}</p>
      <button class="secondary" type="button" @click="load()">重新加载投递尝试</button>
    </div>
    <p v-else-if="!rows.length" class="detail">暂无投递尝试</p>
    <template v-else>
      <ol class="timeline">
        <li v-for="item in rows" :key="item.id" :class="item.status">
          <details>
            <summary>
              <span class="attempt-line">
                <strong>Attempt #{{ item.attempt_number }}</strong>
                <span>{{ outcome(item) }}</span>
                <span v-if="item.duration_ms !== null">{{ item.duration_ms }} ms</span>
              </span>
              <span class="attempt-line">
                <time :datetime="item.started_at">{{ localTime(item.started_at) }}</time>
                <span class="result">{{ attemptStates[item.status] }}</span>
              </span>
            </summary>
            <dl class="endpoint-metadata">
              <dt>调度代次</dt><dd>{{ item.generation }}</dd>
              <dt>HTTP 状态码</dt><dd>{{ item.http_status_code ?? '—' }}</dd>
              <dt>响应摘要</dt><dd>{{ item.response_body ?? '—' }}</dd>
              <dt>错误信息</dt><dd>{{ item.error_message ?? '—' }}</dd>
              <dt>开始时间</dt><dd>{{ localTime(item.started_at) }}</dd>
              <dt>完成时间</dt><dd>{{ item.completed_at ? localTime(item.completed_at) : '—' }}</dd>
              <dt>执行耗时</dt><dd>{{ item.duration_ms === null ? '—' : item.duration_ms + ' ms' }}</dd>
            </dl>
          </details>
        </li>
      </ol>
      <Pagination v-if="total > pageSize" label="投递尝试" :page="page" :page-size="pageSize" :total="total" @change="load" />
    </template>
  </section>
</template>

<style scoped>
.attempts { margin-top: 24px; }
h3 { margin-bottom: 12px; scroll-margin-top: 12px; }
h3 span { color: var(--muted); font-size: .85rem; font-weight: 500; margin-left: 4px; }
.timeline { margin: 0; padding: 0; list-style: none; }
li { position: relative; padding: 0 0 12px 23px; --tone: var(--blue); }
li.succeeded { --tone: #178356; }
li.failed { --tone: var(--danger); }
li.unknown { --tone: #a15b08; }
li:not(:last-child)::before { content: ''; position: absolute; left: 5px; top: 20px; bottom: -20px; width: 2px; background: var(--line); }
li::after { content: ''; position: absolute; left: 1px; top: 16px; width: 10px; height: 10px; border-radius: 50%; background: var(--tone); box-shadow: 0 0 0 3px white; }
summary { position: relative; cursor: pointer; list-style: none; padding: 10px 26px 10px 12px; border-radius: 8px; background: #f6f9fd; }
summary:hover { background: #eef4ff; }
summary::after { content: ''; position: absolute; right: 14px; top: 18px; width: 6px; height: 6px; border: solid var(--muted); border-width: 0 2px 2px 0; transform: rotate(45deg); }
details[open] summary::after { transform: rotate(225deg); }
.attempt-line { display: flex; align-items: center; flex-wrap: wrap; gap: 4px 14px; font-size: .84rem; color: var(--muted); font-variant-numeric: tabular-nums; }
.attempt-line + .attempt-line { margin-top: 6px; font-size: .8rem; }
strong { color: var(--text); }
.result { color: var(--tone); font-weight: 600; }
dl { margin: 6px 12px; font-size: .83rem; }
.attempts dt, .attempts dd { padding-block: 6px; }
</style>
