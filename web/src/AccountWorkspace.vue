<script setup lang="ts">
import { computed, ref } from 'vue'
import InviteInbox from './InviteInbox.vue'
import { errorMessage, needsRefresh, useAccountList, type Organisation } from './organisations'
import type { SessionRequest, User } from './session'

const props = defineProps<{ user: User; request: SessionRequest }>()
defineEmits<{ logout: [] }>()
const path = '/v1/organisations'
const { items: organisations, loading, error, refresh } = useAccountList<Organisation>(props.request, path)
const ownsOrganisation = computed(() => organisations.value.some(org => org.role_type === 'owner'))
const name = ref('')
const email = ref('')
const pending = ref<'create' | 'invite' | null>(null)
const feedback = ref('')
const failed = ref(false)

async function submitOrganisation(org?: Organisation) {
  if (pending.value || loading.value || error.value) return
  if (org ? org.role_type !== 'owner' : ownsOrganisation.value) return
  pending.value = org ? 'invite' : 'create'
  feedback.value = ''
  failed.value = false
  try {
    if (org) {
      await props.request(path + '/' + encodeURIComponent(org.id) + '/invites', { body: { email: email.value.trim() } })
      email.value = ''
      feedback.value = '邀请已发送。'
    } else {
      await props.request(path, { body: { name: name.value.trim() } })
      name.value = ''
      feedback.value = '组织已创建。'
    }
    await refresh()
  } catch (cause) {
    failed.value = true
    feedback.value = errorMessage(cause)
    if (needsRefresh(cause)) await refresh()
  } finally {
    pending.value = null
  }
}
</script>

<template>
  <div class="account-shell">
    <header class="account-header">
      <div class="account-bar">
        <div class="account-brand"><i class="mark" aria-hidden="true"></i>Hooklane</div>
        <InviteInbox :request="request" @organisations-changed="refresh" />
      </div>
    </header>
    <main class="account-layout">
      <section class="organisation-section" aria-labelledby="org-title">
        <h1 id="org-title">我的组织</h1>
        <p v-if="feedback" :class="['message', { error: failed }]" :role="failed ? 'alert' : 'status'">{{ feedback }}</p>
        <p v-if="error" class="message error" role="alert">{{ error }}
          <button class="quiet" type="button" @click="refresh">重新加载组织</button>
        </p>
        <p v-else-if="loading" class="detail" role="status">正在加载组织…</p>
        <ul v-if="organisations.length" class="organisation-list">
          <li v-for="org in organisations" :key="org.id" class="organisation-card">
            <div class="organisation-heading"><h2>{{ org.name }}</h2>
              <span class="role-tag">{{ org.role_type === 'owner' ? '创建者' : '成员' }}</span>
            </div>
            <form v-if="org.role_type === 'owner'" @submit.prevent="submitOrganisation(org)">
              <label :for="'email-' + org.id">受邀人邮箱</label>
              <div class="form-line">
                <input :id="'email-' + org.id" v-model="email" type="email" required autocomplete="off"
                  placeholder="name@example.com" :disabled="!!pending || loading || !!error">
                <button class="action" :disabled="!!pending || loading || !!error">发送邀请</button>
              </div>
            </form>
          </li>
        </ul>
        <p v-else-if="!loading && !error" class="detail">你还没有加入组织。</p>
        <form v-if="!ownsOrganisation && !loading && !error" class="create-card" @submit.prevent="submitOrganisation()">
          <label for="organisation-name">组织名称</label>
          <div class="form-line">
            <input id="organisation-name" v-model="name" required autocomplete="off" :disabled="!!pending">
            <button class="action" :disabled="!!pending || !name.trim()">创建组织</button>
          </div>
        </form>
      </section>
      <section class="profile-card" aria-labelledby="profile-title">
        <h2 id="profile-title">账户信息</h2>
        <dl>
          <dt>邮箱</dt><dd>{{ user.email }}</dd>
          <dt>用户 ID</dt><dd class="mono">{{ user.id }}</dd>
          <dt>注册时间</dt><dd><time :datetime="user.created_at">{{ new Date(user.created_at).toLocaleString('zh-CN') }}</time></dd>
        </dl>
        <button class="quiet logout" type="button" @click="$emit('logout')">退出登录</button>
      </section>
    </main>
  </div>
</template>
