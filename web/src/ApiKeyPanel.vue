<script setup lang="ts">
import { onActivated, onBeforeUnmount, onDeactivated, ref, shallowRef, watchEffect } from 'vue'
import ApiKeyDialog from './ApiKeyDialog.vue'
import FormDialog from './FormDialog.vue'
import Icon from './Icon.vue'
import Pagination from './Pagination.vue'
import { copyText, localTime } from './display'
import { message } from './message'
import { errorMessage } from './organisations'
import { APIError, type SessionRequest } from './session'
import { usePagedList } from './usePagedList'

const statuses = { active: '有效', expired: '已过期', revoked: '已撤销' } as const
interface KeySummary {
  id: string
  project_id: string
  name: string
  key_prefix: string
  status: keyof typeof statuses
  created_at: string
  expires_at: string | null
  revoked_at: string | null
}

const props = defineProps<{ collection: string; projectId: string; request: SessionRequest }>()
const active = ref(false)
const creating = ref(false)
const exampleOpen = ref(false)
const revoking = shallowRef<KeySummary>()
const revokeError = ref('')
const busy = ref(false)
const scope = new AbortController()

const example = [
  'curl -X POST ' + window.location.origin + '/v1/events',
  '-H "Authorization: Bearer $HOOKLANE_API_KEY"',
  '-H "Content-Type: application/json"',
  '-H "Idempotency-Key: order-paid-10001"',
  '-d \'{"event_type":"order.paid","data":{"order_id":"ORDER-10001","amount":199.99}}\'',
].join(' \\\n  ')

function list(query: URLSearchParams, signal: AbortSignal) {
  return props.request(props.collection + '?' + query, { signal })
}

function valid(row: KeySummary) {
  return row?.project_id === props.projectId && typeof row.id === 'string' && typeof row.name === 'string' &&
    /^hlk_[A-Za-z0-9_-]{16}$/.test(row.key_prefix) && Object.hasOwn(statuses, row.status) &&
    typeof row.created_at === 'string' && (row.expires_at === null || typeof row.expires_at === 'string') &&
    (row.revoked_at === null || typeof row.revoked_at === 'string') && !('key' in row) && !('key_hash' in row)
}

function problem(cause: unknown) {
  if (cause instanceof APIError && cause.status === 404) return '资源不存在或不可访问。'
  return errorMessage(cause)
}

const { viewport, rows, loading, error, page, pageSize, total, readPage } = usePagedList(list, valid, problem)

// 密钥过期时重新读取服务端状态。切出面板或换页后释放原定时器。
watchEffect(onCleanup => {
  if (!active.value || loading.value || error.value) return
  const now = Date.now()
  const expires = rows.value.flatMap(row => row.status === 'active' && row.expires_at ? [Date.parse(row.expires_at)] : [])
  const next = Math.min(...expires.filter(time => time > now))
  if (!Number.isFinite(next)) return
  const timer = window.setTimeout(() => void readPage(), Math.min(next - now + 100, 2_147_483_647))
  onCleanup(() => window.clearTimeout(timer))
})

async function revoke() {
  const row = revoking.value
  if (!row || busy.value) return
  busy.value = true
  revokeError.value = ''
  try {
    await props.request(props.collection + '/' + encodeURIComponent(row.id) + '/revoke', {
      method: 'POST', signal: scope.signal,
    })
    if (scope.signal.aborted) return
    if (active.value) {
      revoking.value = undefined
      message.success('密钥已撤销。')
      await readPage()
    }
  } catch (cause) {
    if (!active.value || scope.signal.aborted || (cause instanceof APIError && cause.status === 401)) return
    revokeError.value = problem(cause)
  } finally {
    busy.value = false
  }
}

onActivated(() => {
  active.value = true
  if (pageSize.value) void readPage()
})
onDeactivated(() => {
  active.value = false
  creating.value = false
  exampleOpen.value = false
  revoking.value = undefined
})
onBeforeUnmount(() => scope.abort())
</script>

<template>
  <section class="console-panel key-panel" aria-label="API Keys">
    <div class="panel-tools">
      <h2>密钥列表</h2>
      <button class="secondary" type="button" aria-haspopup="dialog" @click="exampleOpen = true">接入示例</button>
      <button class="action" type="button" aria-haspopup="dialog" :disabled="loading || busy || !!error" @click="creating = true">
        <Icon name="plus" />创建密钥
      </button>
    </div>
    <div class="data-columns key-grid" aria-hidden="true">
      <span>名称与公开前缀</span><span>状态</span><span>创建时间</span><span>过期时间</span><span>撤销时间</span><span>操作</span>
    </div>
    <div ref="viewport" class="data-viewport">
      <p v-if="loading" class="panel-state" role="status">正在加载密钥…</p>
      <div v-else-if="error" class="panel-state">
        <p class="message error" role="alert">{{ error }}</p>
        <button class="secondary" type="button" @click="readPage()">重新加载密钥</button>
      </div>
      <ul v-else-if="rows.length" class="data-list" aria-label="API Key 列表">
        <li v-for="row in rows" :key="row.id" class="key-grid">
          <div class="key-identity">
            <strong class="truncate" :title="row.name">{{ row.name }}</strong>
            <code class="mono">{{ row.key_prefix }}</code>
          </div>
          <span class="key-status" :class="row.status">{{ statuses[row.status] }}</span>
          <div class="key-dates">
            <div><span>创建时间</span><time :datetime="row.created_at">{{ localTime(row.created_at) }}</time></div>
            <div><span>过期时间</span><time v-if="row.expires_at" :datetime="row.expires_at">{{ localTime(row.expires_at) }}</time><template v-else>永久有效</template></div>
            <div><span>撤销时间</span><time v-if="row.revoked_at" :datetime="row.revoked_at">{{ localTime(row.revoked_at) }}</time><template v-else>—</template></div>
          </div>
          <button v-if="row.status === 'active'" type="button" class="row-action" :disabled="busy" aria-haspopup="dialog"
            @click="revokeError = ''; revoking = row">撤销</button>
        </li>
      </ul>
      <div v-else class="panel-state key-empty">
        <span class="project-icon"><Icon name="key" /></span>
        <h3>暂无 API Key</h3>
        <p>创建密钥后，外部系统即可向本项目提交事件。</p>
      </div>
    </div>
    <Pagination label="API Key" :page="page" :page-size="pageSize" :total="total" :disabled="busy || loading" @change="readPage" />

    <ApiKeyDialog v-if="creating" :collection="collection" :project-id="projectId" :request="request"
      @close="creating = false" @refresh="readPage(0)" />

    <FormDialog v-if="revoking" title="撤销密钥" :busy="busy" :error="revokeError" @cancel="revoking = undefined">
      <p class="key-confirm">确认撤销「{{ revoking.name }}」<code class="mono">{{ revoking.key_prefix }}</code>？</p>
      <p class="detail">撤销后无法恢复，相关业务系统将无法继续使用该密钥提交事件。</p>
      <div class="dialog-actions">
        <button type="button" class="secondary" autofocus :disabled="busy" @click="revoking = undefined">取消</button>
        <button type="button" class="confirm-remove" :disabled="busy" @click="revoke">{{ busy ? '正在撤销…' : '确认撤销' }}</button>
      </div>
    </FormDialog>

    <FormDialog v-if="exampleOpen" class="key-example" title="接入示例" :busy="false" @cancel="exampleOpen = false">
      <p class="detail" tabindex="-1" autofocus>设置环境变量 <code>HOOKLANE_API_KEY</code> 后，在 Bash 中运行以下命令。</p>
      <pre class="mono" tabindex="0">{{ example }}</pre>
      <p class="detail">新事件请更换幂等键。重试同一事件时，请沿用原幂等键和请求内容。</p>
      <div class="dialog-actions">
        <button type="button" class="secondary" @click="exampleOpen = false">关闭</button>
        <button type="button" class="action" @click="copyText(example, '接入示例')"><Icon name="copy" />复制示例</button>
      </div>
    </FormDialog>
  </section>
</template>

<style scoped>
.key-panel { --row-height: 66px; }
.panel-tools h2 { margin-right: auto; }
.key-grid { grid-template-columns: minmax(0, 1.35fr) 84px repeat(3, minmax(141px, 1fr)) 44px; }
.key-identity { display: grid; gap: 4px; min-width: 0; }
.key-identity code { font-size: .8rem; color: var(--muted); }
.key-dates { display: contents; color: var(--muted); font-size: .85rem; }
.key-dates span { display: none; }
.key-status { justify-self: start; padding: 3px 8px; border-radius: 6px; font-size: .8rem; }
.key-status.active { color: #166348; background: #e1f5ed; }
.key-status.expired { color: #8e5109; background: #fff1d5; }
.key-status.revoked { color: #556681; background: #eef2f7; }
.key-grid .row-action { color: var(--danger); }
.key-confirm { overflow-wrap: anywhere; line-height: 1.65; margin-bottom: 12px; }
.key-example { width: min(660px, calc(100% - 32px)); }
.key-example pre {
  margin: 14px 0;
  color: #e6efff;
  background: #132440;
  padding: 16px;
  border-radius: 10px;
  font-size: .84rem;
  line-height: 1.7;
  white-space: pre-wrap;
  overflow-wrap: anywhere;
}
@media (max-width: 980px) {
  .key-grid { grid-template-columns: minmax(0, 1fr) 64px repeat(3, 114px) 36px; }
  .key-dates time { white-space: normal; }
}
@media (max-width: 740px) {
  .key-panel { --row-height: 98px; }
  .data-columns.key-grid span { display: none; }
  .key-panel .data-list .key-grid { grid-template-columns: minmax(0, 1fr) auto 36px; padding: 5px 4px; gap: 6px; }
  .key-identity { gap: 1px; }
  .key-identity code { font-size: .74rem; }
  .key-dates {
    display: grid;
    grid-column: 1 / -1;
    grid-template-columns: repeat(3, minmax(0, 1fr));
    gap: 6px;
    font-size: .74rem;
  }
  .key-dates span { display: block; font-size: .7rem; margin-bottom: 2px; }
  .key-dates time { font-size: inherit; }
  .key-status { padding-inline: 6px; }
}
@media (max-width: 480px) {
  .key-panel { --row-height: 116px; }
  .form-dialog { padding: 18px; }
  .key-example pre { padding: 12px; margin-block: 9px; font-size: .8rem; line-height: 1.5; }
  .key-example .detail { font-size: .85rem; }
}
@media (max-width: 540px) {
  .panel-tools h2 { display: none; }
}
@media (max-height: 540px) {
  .key-empty { padding: 0; gap: 2px; font-size: .8rem; }
  .key-empty .project-icon { display: none; }
  .key-panel { --row-height: 52px; }
}
@media (max-height: 540px) and (max-width: 740px) {
  .key-panel { --row-height: 78px; }
  .key-panel .data-list .key-grid { padding-block: 1px; row-gap: 0; }
}
</style>
