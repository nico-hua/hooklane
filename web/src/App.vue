<script setup lang="ts">
import { ref, onMounted, onBeforeUnmount } from 'vue'
import BrandPanel from './BrandPanel.vue'

interface User { id: string; email: string; created_at: string }
type Stage = 'form' | 'checking' | 'retry' | 'account'
type Mode = 'login' | 'register'
const tokenKey = 'hooklane.access_token'
const stage = ref<Stage>(localStorage.getItem(tokenKey)?.trim() ? 'checking' : 'form')
const mode = ref<Mode>('login')
const email = ref('')
const password = ref('')
const error = ref('')
const notice = ref('')
const busy = ref(false)
const user = ref<User | null>(null)
let revision = 0

function selectMode(next: Mode) {
  mode.value = next
  password.value = ''
  error.value = ''
  notice.value = ''
}

function showLogin(message = '') {
  user.value = null
  selectMode('login')
  notice.value = message
  stage.value = 'form'
}

function logout() {
  ++revision
  localStorage.removeItem(tokenKey)
  email.value = ''
  showLogin()
}

async function restore() {
  const current = ++revision
  busy.value = false
  user.value = null
  password.value = ''
  const token = localStorage.getItem(tokenKey)
  if (!token?.trim()) {
    showLogin()
    return
  }
  stage.value = 'checking'
  try {
    const res = await fetch('/v1/auth/me', {
      headers: { Authorization: 'Bearer ' + token },
      cache: 'no-store',
      signal: AbortSignal.timeout(10000),
    })
    if (current !== revision) return
    if (res.status === 401) {
      const body = await res.json().catch(() => null)
      if (current !== revision) return
      localStorage.removeItem(tokenKey)
      showLogin(body?.code === 'token_expired' ? '登录已过期，请重新登录' : '')
      return
    }
    if (!res.ok) throw new Error()
    const profile: User = await res.json()
    if (current !== revision) return
    user.value = profile
    stage.value = 'account'
  } catch {
    if (current === revision) stage.value = 'retry'
  }
}

async function submit() {
  if (busy.value || stage.value !== 'form') return
  busy.value = true
  const current = ++revision
  error.value = ''
  notice.value = ''
  try {
    const res = await fetch('/v1/auth/' + mode.value, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ email: email.value, password: password.value }),
      signal: AbortSignal.timeout(10000),
    })
    if (current !== revision) return
    if (!res.ok) {
      if (mode.value === 'login' && res.status === 401) error.value = '邮箱或密码错误'
      else if (mode.value === 'register' && res.status === 409) error.value = '邮箱已注册'
      else if (res.status === 400) error.value = '请检查邮箱格式和密码要求'
      else error.value = '服务暂时不可用，请重试'
      return
    }
    const body = await res.json()
    if (current !== revision) return
    if (mode.value === 'register') {
      email.value = body.email
      showLogin('注册成功，请登录')
    } else {
      if (typeof body.access_token !== 'string' || !body.access_token) throw new Error()
      localStorage.setItem(tokenKey, body.access_token)
      password.value = ''
      await restore()
    }
  } catch {
    if (current === revision) error.value = '请求未完成，请重试'
  } finally {
    if (current === revision) busy.value = false
  }
}

function syncSession(event: StorageEvent) {
  if (event.storageArea === localStorage && (event.key === tokenKey || event.key === null)) void restore()
}
onMounted(() => {
  window.addEventListener('storage', syncSession)
  void restore()
})
onBeforeUnmount(() => {
  ++revision
  window.removeEventListener('storage', syncSession)
})
</script>

<template>
  <main class="shell">
    <BrandPanel />
    <section class="workspace" aria-labelledby="panel-title">
      <div class="panel">
        <template v-if="stage === 'form'">
          <h1 id="panel-title">{{ mode === 'login' ? '登录账户' : '创建账户' }}</h1>
          <div class="modes" role="group" aria-label="认证方式">
            <button v-for="item in (['login', 'register'] as const)" :key="item" type="button"
              :aria-pressed="mode === item" :disabled="busy"
              @click="mode !== item && selectMode(item)">{{ item === 'login' ? '登录' : '注册' }}</button>
          </div>
          <form @submit.prevent="submit">
            <label for="email">邮箱</label>
            <input id="email" v-model="email" type="email" required autocomplete="email" placeholder="name@example.com" :disabled="busy">
            <label for="password">密码</label>
            <input id="password" v-model="password" type="password" required :disabled="busy"
              :autocomplete="mode === 'login' ? 'current-password' : 'new-password'"
              :aria-describedby="mode === 'register' ? 'password-hint' : undefined" placeholder="输入密码">
            <small v-if="mode === 'register'" id="password-hint">至少 8 个字符，UTF-8 编码后最多 72 字节。</small>
            <p v-if="error" class="message error" role="alert">{{ error }}</p>
            <p v-if="notice" class="message" role="status">{{ notice }}</p>
            <button class="primary" type="submit" :disabled="busy">
              {{ busy ? '正在提交…' : mode === 'login' ? '登录账户' : '注册账户' }} <span aria-hidden="true">↗</span>
            </button>
          </form>
        </template>
        <template v-else-if="stage === 'checking'">
          <h1 id="panel-title" aria-live="polite" class="state-title">正在验证登录状态</h1>
        </template>
        <template v-else-if="stage === 'retry'">
          <h1 id="panel-title" class="state-title">暂时无法验证登录状态</h1>
          <p class="detail">请检查网络连接，或稍后重试。</p>
          <button class="primary" @click="restore">重试 <span aria-hidden="true">↗</span></button>
        </template>
        <template v-else-if="user">
          <h1 id="panel-title">账户信息</h1>
          <dl>
            <dt>邮箱</dt><dd>{{ user.email }}</dd>
            <dt>用户 ID</dt><dd class="mono">{{ user.id }}</dd>
            <dt>注册时间</dt><dd><time :datetime="user.created_at">{{ new Date(user.created_at).toLocaleString('zh-CN') }}</time></dd>
          </dl>
          <button class="primary" @click="logout">退出登录 <span aria-hidden="true">↗</span></button>
        </template>
      </div>
    </section>
  </main>
</template>
