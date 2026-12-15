<script setup lang="ts">
import { onBeforeUnmount, ref, shallowRef, watch } from 'vue'
import Icon from './Icon.vue'
import { localTime } from './display'
import type { CircuitBreakerStatus } from './endpoints'
import { APIError, type SessionRequest } from './session'

const props = defineProps<{ enabled: boolean; path: string; request: SessionRequest }>()
const emit = defineEmits<{ changed: [] }>()
const labels = { closed: '正常', open: '熔断中', half_open: '半开探测' }
const snapshot = shallowRef<CircuitBreakerStatus>()
const loading = ref(false)
const error = ref('')
let pending: AbortController | undefined

async function refresh() {
  pending?.abort()
  pending = new AbortController()
  const { signal } = pending
  loading.value = true
  error.value = ''
  try {
    const res = await props.request(props.path, { signal })
    const value: CircuitBreakerStatus = await res.json()
    if (signal.aborted) return
    if (typeof value?.enabled !== 'boolean' || !Object.hasOwn(labels, value.state)) throw new Error()
    // 其他创建者可能修改了开关，编辑表单也应基于最新端点信息。
    if (value.enabled !== props.enabled) emit('changed')
    else snapshot.value = value
  } catch (cause) {
    if (signal.aborted || (cause instanceof APIError && cause.status === 401)) return
    snapshot.value = undefined
    error.value = cause instanceof APIError && cause.status === 404 ? '资源不存在或不可访问。' : '熔断状态暂不可用'
  } finally {
    if (!signal.aborted) loading.value = false
  }
}

watch(() => [props.path, props.enabled], () => {
  pending?.abort()
  snapshot.value = undefined
  error.value = ''
  loading.value = false
  if (props.enabled) void refresh()
}, { immediate: true })
onBeforeUnmount(() => pending?.abort())
</script>

<template>
  <section class="breaker" aria-label="熔断保护" :aria-busy="loading">
    <div class="breaker-heading">
      <strong>熔断保护</strong>
      <span class="setting">{{ enabled ? '已启用熔断' : '未启用熔断' }}</span>
      <button type="button" class="row-action" :disabled="loading" aria-label="刷新熔断状态" @click="refresh">
        <Icon name="refresh" />{{ loading ? '刷新中' : '刷新状态' }}
      </button>
    </div>
    <p v-if="error" class="unavailable" role="status">{{ error }}</p>
    <template v-else-if="enabled && snapshot">
      <div class="metrics" aria-live="polite">
        <div>当前状态<strong class="state" :class="snapshot.state">{{ labels[snapshot.state] }}</strong></div>
        <div>窗口内请求<strong>{{ snapshot.total_requests }} 次</strong></div>
        <div>失败率<strong>{{ snapshot.failure_rate.toFixed(2) }}%</strong></div>
      </div>
      <div v-if="snapshot.open_until" class="until">冷却结束时间
        <time :datetime="snapshot.open_until">{{ localTime(snapshot.open_until) }}</time>
      </div>
    </template>
  </section>
</template>

<style scoped>
.breaker { border: 1px solid #dce6f8; border-radius: 10px; background: #f5f8ff; padding: 6px 16px; margin-bottom: 8px; }
.breaker-heading, .row-action, .state { display: flex; align-items: center; gap: 6px; }
.breaker-heading { flex-wrap: wrap; gap: 8px; font-size: .93rem; }
.setting, .metrics, .until, .unavailable { color: var(--muted); font-size: .82rem; }
.row-action { margin-left: auto; }
.row-action svg { width: 15px; height: 15px; }
.metrics { display: grid; grid-template-columns: repeat(3, 1fr); gap: 6px; border-top: 1px solid #dce6f8; padding: 12px 0 8px; }
.metrics strong { display: block; color: var(--text); margin-top: 5px; font-size: .95rem; font-variant-numeric: tabular-nums; overflow-wrap: anywhere; }
.metrics .state { display: flex; color: #117355; }
.state::before { content: ''; width: 7px; height: 7px; background: currentColor; border-radius: 50%; }
.metrics .open { color: var(--danger); }
.metrics .half_open { color: #975701; }
.until, .unavailable { margin: 4px 0 8px; }
.until time { color: var(--text); margin-left: 4px; }
@media (max-width: 440px) {
  .breaker { padding-inline: 10px; }
  .metrics strong { font-size: .85rem; }
}
</style>
