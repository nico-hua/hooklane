<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import FormDialog from './FormDialog.vue'
import Icon from './Icon.vue'
import InviteInbox from './InviteInbox.vue'
import MemberRoster from './MemberRoster.vue'
import ProjectPage from './ProjectPage.vue'
import { projectHref, readProjectRoute, type ProjectTab } from './projectRoutes'
import { message } from './message'
import { errorMessage, needsRefresh, useAccountList, type Organisation } from './organisations'
import { APIError, type SessionRequest, type User } from './session'
import './workspace.css'
import './projectConsole.css'

const props = defineProps<{ user: User; request: SessionRequest }>()
const emit = defineEmits<{ logout: [] }>()
const path = '/v1/organisations'
const { items: organisations, loading, error, refresh } = useAccountList<Organisation>(props.request, path)
const ownedOrganisation = computed(() => organisations.value.find(org => org.role_type === 'owner')?.id)
const route = ref(readProjectRoute())
const selectedOrganisation = computed(() => organisations.value.find(org => org.id.toLowerCase() === route.value?.organisationID))
const name = ref('')
const email = ref('')
const inviteOpen = ref(false)
const inviteError = ref('')
const pending = ref<'create' | 'invite' | null>(null)
let active = true

watch(ownedOrganisation, () => {
  inviteOpen.value = false
  email.value = ''
})
onMounted(() => window.addEventListener('popstate', syncRoute))
onBeforeUnmount(() => {
  active = false
  window.removeEventListener('popstate', syncRoute)
})

function syncRoute() {
  inviteOpen.value = false
  const previous = route.value
  route.value = readProjectRoute()
  message.clear()
  // 同一项目内的历史导航只切换标签，保留列表、筛选条件及当前页。
  if (previous?.projectID && previous.projectID === route.value?.projectID &&
    previous.organisationID === route.value.organisationID) return
  void refresh()
}

function changeTab(tab: ProjectTab) {
  if (!route.value?.projectID || route.value.tab === tab) return
  const url = new URL(window.location.href)
  url.searchParams.set('tab', tab)
  window.history.pushState(null, '', url)
  syncRoute()
}

function navigate(event: MouseEvent) {
  if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
  const link = event.currentTarget as HTMLAnchorElement
  event.preventDefault()
  window.history.pushState(null, '', link.pathname)
  syncRoute()
  window.scrollTo(0, 0)
}

function openInvite() {
  email.value = ''
  inviteError.value = ''
  inviteOpen.value = true
}

async function submitOrganisation(org?: Organisation) {
  if (pending.value || loading.value || error.value) return
  if (org ? ownedOrganisation.value !== org.id : ownedOrganisation.value || !name.value.trim()) return
  pending.value = org ? 'invite' : 'create'
  inviteError.value = ''
  try {
    if (org) {
      await props.request(path + '/' + encodeURIComponent(org.id) + '/invites', { method: 'POST', body: { email: email.value.trim() } })
      if (!active) return
      email.value = ''
      inviteOpen.value = false
      message.success('邀请已发送。')
    } else {
      await props.request(path, { method: 'POST', body: { name: name.value.trim() } })
      if (!active) return
      name.value = ''
      message.success('组织已创建。')
    }
    await refresh()
  } catch (cause) {
    if (!active || (cause instanceof APIError && cause.status === 401) || (cause instanceof DOMException && cause.name === 'AbortError')) return
    if (org && inviteOpen.value) inviteError.value = errorMessage(cause)
    else message.error(errorMessage(cause))
    if (needsRefresh(cause)) await refresh()
  } finally {
    pending.value = null
  }
}

async function copyID() {
  try {
    await navigator.clipboard.writeText(props.user.id)
    if (active) message.success('用户 ID 已复制。')
  } catch {
    if (active) message.error('无法访问剪贴板，请选中用户 ID 后复制。')
  }
}

function logout() {
  active = false
  emit('logout')
}
</script>

<template>
  <div class="account-shell" :class="{ 'project-console': route?.projectID }">
    <header class="account-header">
      <div class="account-bar">
        <div class="account-brand"><i class="mark" aria-hidden="true"></i>Hooklane</div>
        <InviteInbox :request="request" @organisations-changed="refresh" />
      </div>
    </header>
    <main v-if="route" class="account-main project-main">
      <a v-if="!route.projectID || loading || error || !selectedOrganisation" class="secondary project-back" href="/" @click="navigate">
        <Icon name="arrow-left" />返回组织列表
      </a>
      <p v-if="loading" class="work-panel work-empty detail" role="status">正在加载组织…</p>
      <div v-else-if="error" class="work-panel work-error">
        <p class="message error" role="alert">{{ error }}</p>
        <button class="secondary" type="button" @click="refresh">重新加载组织</button>
      </div>
      <div v-else-if="!selectedOrganisation" class="work-panel work-error">
        <p class="message error" role="alert">资源不存在或不可访问。</p>
      </div>
      <ProjectPage v-else :key="projectHref(selectedOrganisation.id, route.projectID)" :org="selectedOrganisation"
        :project-id="route.projectID" :tab="route.tab" :request="request" @navigate="navigate" @change-tab="changeTab" />
    </main>
    <main v-else class="account-main">
      <h1 id="org-title">我的组织</h1>
      <div class="account-layout">
        <section class="organisation-section" aria-labelledby="org-title">
          <div v-if="error" class="work-panel work-error">
            <p class="message error" role="alert">{{ error }}</p>
            <button class="secondary" type="button" @click="refresh"><Icon name="refresh" />重新加载组织</button>
          </div>
          <p v-else-if="loading && !organisations.length" class="work-panel work-empty detail" role="status">正在加载组织…</p>
          <ul v-if="!error && organisations.length" class="organisation-list">
            <li v-for="org in organisations" :key="org.id" class="work-panel organisation-card">
              <div class="organisation-heading">
                <span class="org-icon"><Icon name="building" /></span>
                <div class="org-identity">
                  <h2>{{ org.name }}</h2>
                  <p class="org-role">我的角色 <span aria-hidden="true">·</span> <strong>{{ org.role_type === 'owner' ? '创建者' : '成员' }}</strong></p>
                </div>
                <div class="org-actions">
                  <a class="secondary project-entry" :href="projectHref(org.id)" @click="navigate">项目列表</a>
                  <button v-if="org.role_type === 'owner'" class="action invite-toggle" type="button"
                    aria-haspopup="dialog" :disabled="!!pending || loading" @click="openInvite">
                    <Icon name="user-plus" />邀请成员
                  </button>
                </div>
              </div>
              <MemberRoster :key="org.role_type" :organisation="org" :request="request" :checking-access="loading" @access-changed="refresh" />
              <FormDialog v-if="inviteOpen && org.role_type === 'owner'" title="邀请成员" :busy="!!pending" :error="inviteError" @cancel="inviteOpen = false">
                <form @submit.prevent="submitOrganisation(org)">
                  <label :for="'email-' + org.id">受邀人邮箱</label>
                  <input :id="'email-' + org.id" v-model="email" type="email" required autocomplete="off"
                    placeholder="name@example.com" :disabled="!!pending || loading">
                  <div class="dialog-actions">
                    <button class="secondary" type="button" :disabled="!!pending" @click="inviteOpen = false">取消</button>
                    <button class="action" :disabled="!!pending || loading || !email.trim()"><Icon name="mail" />发送邀请</button>
                  </div>
                </form>
              </FormDialog>
            </li>
          </ul>
          <section v-if="!ownedOrganisation && !loading && !error" class="work-panel create-card" aria-labelledby="create-title">
            <div class="create-heading">
              <span class="org-icon"><Icon name="building" /></span>
              <div><h2 id="create-title">创建组织</h2><p v-if="!organisations.length" class="detail">你还没有加入组织。</p></div>
            </div>
            <form @submit.prevent="submitOrganisation()">
              <label for="organisation-name">组织名称</label>
              <div class="work-form-line">
                <input id="organisation-name" v-model="name" required autocomplete="off" :disabled="!!pending">
                <button class="action" :disabled="!!pending || !name.trim()"><Icon name="plus" />创建组织</button>
              </div>
            </form>
          </section>
        </section>
        <section class="work-panel profile-card" aria-labelledby="profile-title">
          <h2 id="profile-title">账户信息</h2>
          <div class="profile-identity">
            <span class="profile-avatar" aria-hidden="true">{{ user.email.charAt(0).toUpperCase() }}</span>
            <div><span class="profile-label">邮箱</span><p>{{ user.email }}</p></div>
          </div>
          <dl class="profile-details">
            <dt><Icon name="key" />用户 ID</dt>
            <dd class="mono"><span>{{ user.id }}</span><button class="work-icon-button" type="button" aria-label="复制用户 ID" title="复制用户 ID" @click="copyID"><Icon name="copy" /></button></dd>
            <dt><Icon name="calendar" />注册时间</dt>
            <dd><time :datetime="user.created_at">{{ new Date(user.created_at).toLocaleString('zh-CN') }}</time></dd>
          </dl>
          <button class="secondary logout" type="button" @click="logout"><Icon name="log-out" />退出登录</button>
        </section>
      </div>
    </main>
  </div>
</template>
