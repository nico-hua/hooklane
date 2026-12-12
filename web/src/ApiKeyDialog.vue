<script setup lang="ts">
import { nextTick, onBeforeUnmount, onMounted, ref, useId } from 'vue'
import FormDialog from './FormDialog.vue'
import Icon from './Icon.vue'
import { copyText } from './display'
import { errorMessage } from './organisations'
import { APIError, type SessionRequest } from './session'

const props = defineProps<{ collection: string; projectId: string; request: SessionRequest }>()
const emit = defineEmits<{ close: []; refresh: [] }>()
const id = useId()
const scope = new AbortController()
const name = ref('')
const validity = ref('30')
const custom = ref('')
const busy = ref(false)
const error = ref('')
const secret = ref('')
const copyButton = ref<HTMLButtonElement>()

// 完整密钥不进入列表或父组件。浏览器保留页面快照前同样清除弹窗内容。
function close() {
  secret.value = ''
  emit('close')
}

onMounted(() => window.addEventListener('pagehide', close))
onBeforeUnmount(() => {
  window.removeEventListener('pagehide', close)
  scope.abort()
  secret.value = ''
})

async function create() {
  if (busy.value || secret.value) return
  const trimmed = name.value.trim()
  if (!trimmed || Array.from(trimmed).length > 100) {
    error.value = '密钥名称需要 1～100 个字符。'
    return
  }
  let expiresAt: string | null = null
  if (validity.value !== 'permanent') {
    const expiry = validity.value === 'custom'
      ? new Date(custom.value)
      : new Date(Date.now() + Number(validity.value) * 86_400_000)
    if (!(expiry.getTime() > Date.now())) {
      error.value = '过期时间必须晚于当前时间。'
      return
    }
    expiresAt = expiry.toISOString()
  }

  busy.value = true
  error.value = ''
  try {
    const response = await props.request(props.collection, {
      method: 'POST', body: { name: trimmed, expires_at: expiresAt }, signal: scope.signal,
    })
    const created = await response.json()
    if (scope.signal.aborted) return
    if (created?.project_id !== props.projectId || typeof created.key !== 'string' ||
      !/^hlk_[A-Za-z0-9_-]{16}\.[A-Za-z0-9_-]{43}$/.test(created.key)) throw new Error()
    secret.value = created.key
    emit('refresh')
    await nextTick()
    copyButton.value?.focus()
  } catch (cause) {
    if (scope.signal.aborted || (cause instanceof APIError && cause.status === 401)) return
    if (cause instanceof APIError && cause.status < 500) {
      error.value = cause.status === 400 ? '请检查密钥名称和过期时间。' : errorMessage(cause)
    } else {
      // 连接断开时服务端可能已经创建成功。先查列表，避免自动重试产生额外凭据。
      error.value = '未能确认创建结果。请检查列表，若密钥已生成但未保存，请先撤销再重新创建。'
      emit('refresh')
    }
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <FormDialog :title="secret ? '密钥已创建' : '创建密钥'" :busy="busy" :error="error" @cancel="close">
    <template v-if="secret">
      <p role="status" class="key-warning"><Icon name="alert" />请妥善保存此密钥，关闭窗口后将无法再次查看。</p>
      <code class="secret mono" aria-label="完整 API Key">{{ secret }}</code>
      <div class="dialog-actions">
        <button type="button" class="secondary" @click="close">关闭</button>
        <button ref="copyButton" type="button" class="action" @click="copyText(secret, 'API Key')">
          <Icon name="copy" />复制密钥
        </button>
      </div>
    </template>
    <form v-else class="endpoint-form" @submit.prevent="create">
      <label :for="id + '-name'">密钥名称</label>
      <input :id="id + '-name'" v-model="name" placeholder="order-service" required autofocus autocomplete="off" :disabled="busy">
      <label :for="id + '-validity'">有效期</label>
      <select :id="id + '-validity'" v-model="validity" :disabled="busy">
        <option value="7">7 天</option>
        <option value="30">30 天</option>
        <option value="90">90 天</option>
        <option value="permanent">永久有效</option>
        <option value="custom">自定义时间</option>
      </select>
      <template v-if="validity === 'custom'">
        <label :for="id + '-expiry'">过期时间</label>
        <input :id="id + '-expiry'" v-model="custom" type="datetime-local" required :disabled="busy">
        <small>使用当前设备的本地时间。</small>
      </template>
      <p class="key-scope detail"><Icon name="key" />仅可向本项目提交事件（event:write）</p>
      <div class="dialog-actions">
        <button class="secondary" type="button" :disabled="busy" @click="close">取消</button>
        <button class="action" :disabled="busy">{{ busy ? '正在创建…' : '创建密钥' }}</button>
      </div>
    </form>
  </FormDialog>
</template>

<style scoped>
select {
  width: 100%;
  padding: 11px 12px;
  border-radius: 8px;
  border: 1px solid #bdccdd;
  color: var(--text);
  background: white;
  font: inherit;
}
.key-warning, .key-scope { display: flex; align-items: flex-start; gap: 8px; font-size: .87rem; line-height: 1.6; }
.key-warning { color: #86510c; }
.key-scope { margin-top: 16px; }
.key-warning svg, .key-scope svg { margin-top: 2px; }
.secret {
  display: block;
  margin-top: 16px;
  padding: 16px;
  border: 1px solid var(--line);
  border-radius: 10px;
  background: var(--canvas);
  overflow-wrap: anywhere;
  line-height: 1.65;
  user-select: all;
}
</style>
