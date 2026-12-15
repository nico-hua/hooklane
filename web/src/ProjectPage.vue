<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, shallowRef, useId } from 'vue'
import Icon from './Icon.vue'
import PanelTabs from './PanelTabs.vue'
import Pagination from './Pagination.vue'
import { readTotal } from './usePagedList'
import ProjectInfoDialog from './ProjectInfoDialog.vue'
import ProjectNameForm from './ProjectNameForm.vue'
import FormDialog from './FormDialog.vue'
import EndpointPanel from './EndpointPanel.vue'
import EventPanel from './EventPanel.vue'
import DeliveryPanel from './DeliveryPanel.vue'
import ApiKeyPanel from './ApiKeyPanel.vue'
import { message } from './message'
import { errorMessage, type Organisation } from './organisations'
import { projectHref, type Project, type ProjectTab } from './projectRoutes'
import { APIError, type SessionRequest } from './session'

const props = defineProps<{ org: Organisation; projectId?: string; tab: ProjectTab; request: SessionRequest }>()
const emit = defineEmits<{ navigate: [event: MouseEvent]; changeTab: [tab: ProjectTab] }>()
const infoOpen = ref(false)
const panelId = useId()
const sharedTabs = [
  { value: 'endpoints', label: '端点管理', icon: 'endpoint' },
  { value: 'events', label: '事件管理', icon: 'bolt' },
  { value: 'deliveries', label: '投递管理', icon: 'delivery' },
] as const
const keyTab = { value: 'api-keys', label: 'API Keys', icon: 'key' } as const
const listHref = projectHref(props.org.id)
const api = '/v1' + listHref
const scope = new AbortController()
const pageSize = 50
const projects = shallowRef<Project[]>([])
const detail = shallowRef<Project>()
const page = ref(0)
const total = ref(0)
const loading = ref(true)
const error = ref('')
const writeForbidden = ref(false)
const canWrite = computed(() => props.org.role_type === 'owner' && !writeForbidden.value)
const tabs = computed(() => canWrite.value ? [...sharedTabs, keyTab] : sharedTabs)
// 从可见标签中解析深链接，普通成员即便直接打开密钥链接也不会挂载密钥面板。
const activeTab = computed(() => tabs.value.find(item => item.value === props.tab) ?? sharedTabs[0])
const busy = ref(false)
const newName = ref('')
const editID = ref('')
const editedName = ref('')
const renameError = ref('')
let revision = 0

function changeTab(value: string) {
  const selected = tabs.value.find(item => item.value === value)
  if (selected) emit('changeTab', selected.value)
}

function isProject(data: Project | null): data is Project {
  return !!data && typeof data.organisation_id === 'string' && data.organisation_id.toLowerCase() === props.org.id.toLowerCase() &&
    typeof data.id === 'string' && typeof data.name === 'string' && typeof data.created_at === 'string' && typeof data.updated_at === 'string'
}

function problem(cause: unknown) {
  if (cause instanceof APIError) {
    if (cause.status === 403) return '无操作权限。'
    if (cause.status === 404) return '资源不存在或不可访问。'
    if (cause.status === 409 && cause.code === 'project_name_taken') return '本组织已存在同名项目'
  }
  return errorMessage(cause)
}

async function load(index = page.value) {
  const current = ++revision
  loading.value = true
  error.value = ''
  projects.value = []
  detail.value = undefined
  page.value = index
  try {
    const url = props.projectId ? api + '/' + encodeURIComponent(props.projectId) :
      api + '?limit=' + pageSize + '&offset=' + index * pageSize
    const res = await props.request(url, { signal: scope.signal })
    const data = await res.json()
    if (current !== revision) return
    if (props.projectId) {
      if (!isProject(data) || data.id.toLowerCase() !== props.projectId) throw new Error()
      detail.value = data
    } else {
      if (!Array.isArray(data) || !data.every(isProject)) throw new Error()
      total.value = readTotal(res)
      projects.value = data
    }
  } catch (cause) {
    if (current === revision && !(cause instanceof APIError && cause.status === 401)) error.value = problem(cause)
  } finally {
    if (current === revision) loading.value = false
  }
}

onMounted(() => { void load() })
onBeforeUnmount(() => {
  ++revision
  scope.abort()
})

function turnPage(index: number) {
  if (busy.value || loading.value) return
  editID.value = ''
  void load(index)
}

function edit(project: Project) {
  renameError.value = ''
  editID.value = project.id
  editedName.value = project.name
}

async function cancelEdit() {
  const id = editID.value
  editID.value = ''
  await nextTick()
  document.getElementById('rename-' + id)?.focus()
}

async function save(name: string, id?: string) {
  if (busy.value || loading.value || error.value || !canWrite.value) return
  busy.value = true
  renameError.value = ''
  const url = id ? api + '/' + encodeURIComponent(id) : api
  try {
    const response = await props.request(url, { method: id ? 'PATCH' : 'POST', body: { name }, signal: scope.signal })
    if (props.projectId) {
      const updated = await response.json()
      if (!isProject(updated) || updated.id !== props.projectId) throw new Error()
      detail.value = updated
    }
    if (scope.signal.aborted) return
    editID.value = ''
    if (!id) newName.value = ''
    message.success(id ? '项目名称已更新。' : '项目已创建。')
    if (!props.projectId) await load(id ? page.value : 0)
  } catch (cause) {
    if (scope.signal.aborted || (cause instanceof APIError && cause.status === 401)) return
    if (cause instanceof APIError && cause.status === 404) {
      editID.value = ''
      projects.value = []
      detail.value = undefined
      error.value = problem(cause)
    } else {
      if (id && !(cause instanceof APIError && cause.status === 403)) renameError.value = problem(cause)
      else message.error(problem(cause))
      if (cause instanceof APIError && cause.status === 403) {
        writeForbidden.value = true
        editID.value = ''
        await load()
      } else if (!(cause instanceof APIError) || cause.status >= 500) {
        // 写请求的响应可能在提交后丢失，保留草稿并重新读取服务端状态。
        await load()
      }
    }
  } finally {
    busy.value = false
  }
}

function dateTime(value: string) {
  return new Date(value).toLocaleString('zh-CN')
}
</script>

<template>
  <nav v-if="projectId" class="project-crumbs" aria-label="项目导航">
    <a href="/" aria-label="返回组织列表" @click="emit('navigate', $event)">我的组织</a>
    <Icon name="chevron-right" />
    <a class="truncate" :href="listHref" aria-label="返回项目列表" :title="org.name" @click="emit('navigate', $event)">{{ org.name }}</a>
    <Icon name="chevron-right" />
    <span class="truncate" aria-current="page" :title="detail?.name">{{ detail?.name || '项目详情' }}</span>
  </nav>
  <header v-else class="project-heading">
    <div><p class="project-org-name">{{ org.name }}</p><h1>项目列表</h1></div>
  </header>
  <p v-if="loading" class="work-panel work-empty detail" role="status">正在加载项目…</p>
  <div v-else-if="error" class="work-panel work-error">
    <p class="message error" role="alert">{{ error }}</p>
    <button class="secondary" type="button" @click="load()">重新加载项目</button>
  </div>
  <template v-else-if="detail">
    <header class="console-heading">
      <span class="project-icon"><Icon name="folder" /></span>
      <h1 class="truncate" :title="detail.name">{{ detail.name }}</h1>
      <button type="button" class="secondary" aria-haspopup="dialog" @click="infoOpen = true">
        <Icon name="info" />项目信息
      </button>
      <button v-if="canWrite" :id="'rename-' + detail.id" class="secondary" type="button" aria-haspopup="dialog" @click="edit(detail)">
        <Icon name="edit" />改名
      </button>
    </header>
    <section class="work-panel console-card">
      <PanelTabs :model-value="activeTab.value" :items="tabs" label="项目功能" :controls="panelId" @update:model-value="changeTab" />
      <div :id="panelId" role="tabpanel" :aria-label="activeTab.label" class="console-body">
        <KeepAlive>
          <ApiKeyPanel v-if="activeTab.value === 'api-keys'" :collection="api + '/' + encodeURIComponent(detail.id) + '/api-keys'"
            :project-id="detail.id" :request="request" />
          <EndpointPanel v-else-if="activeTab.value === 'endpoints'" :collection="api + '/' + encodeURIComponent(detail.id) + '/endpoints'"
            :project-id="detail.id" :owner="canWrite" :request="request" />
          <DeliveryPanel v-else-if="activeTab.value === 'deliveries'" :project-path="api + '/' + encodeURIComponent(detail.id)"
            :project-id="detail.id" :owner="canWrite" :request="request" />
          <EventPanel v-else :project-path="api + '/' + encodeURIComponent(detail.id)"
            :project-id="detail.id" :owner="canWrite" :request="request" />
        </KeepAlive>
      </div>
    </section>
    <ProjectInfoDialog v-if="infoOpen" :project="detail" :organisation="org.name" @close="infoOpen = false" />
  </template>
  <template v-else>
    <section v-if="canWrite" class="work-panel project-create" aria-labelledby="new-project-title">
      <h2 id="new-project-title">创建项目</h2>
      <ProjectNameForm v-model="newName" :busy="busy" @save="save($event)" />
    </section>
    <section class="work-panel project-list-panel" aria-label="项目列表">
      <template v-if="projects.length">
        <div class="project-columns" :class="{ manageable: canWrite }" aria-hidden="true">
          <span>项目名称</span><span>更新时间</span><span v-if="canWrite">操作</span>
        </div>
        <ul aria-label="项目" class="project-list">
          <li v-for="project in projects" :key="project.id">
            <div class="project-row" :class="{ manageable: canWrite }">
              <a class="project-link" :href="projectHref(org.id, project.id)" @click="emit('navigate', $event)">{{ project.name }}</a>
              <time :datetime="project.updated_at">{{ dateTime(project.updated_at) }}</time>
              <button v-if="canWrite" :id="'rename-' + project.id" class="quiet" type="button" aria-haspopup="dialog" :disabled="busy" @click="edit(project)">改名</button>
            </div>
          </li>
        </ul>
      </template>
      <p v-else class="detail">暂无项目</p>
      <Pagination v-if="total > pageSize" label="项目" :page="page" :page-size="pageSize" :total="total"
        :disabled="busy" @change="turnPage" />
    </section>
  </template>
  <FormDialog v-if="editID && canWrite" title="项目改名" :busy="busy" :error="renameError" @cancel="cancelEdit">
    <ProjectNameForm v-model="editedName" rename :busy="busy" @save="save($event, editID)" @cancel="cancelEdit" />
  </FormDialog>
</template>
