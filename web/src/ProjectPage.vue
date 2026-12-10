<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, shallowRef } from 'vue'
import ProjectNameForm from './ProjectNameForm.vue'
import FormDialog from './FormDialog.vue'
import EndpointPanel from './EndpointPanel.vue'
import { message } from './message'
import { errorMessage, type Organisation } from './organisations'
import { projectHref } from './projectRoutes'
import { APIError, type SessionRequest } from './session'

interface Project {
  id: string
  organisation_id: string
  name: string
  created_at: string
  updated_at: string
}

const props = defineProps<{ org: Organisation; projectId?: string; request: SessionRequest }>()
const emit = defineEmits<{ navigate: [event: MouseEvent] }>()
const listHref = projectHref(props.org.id)
const api = '/v1' + listHref
const scope = new AbortController()
const pageSize = 50
const projects = shallowRef<Project[]>([])
const detail = shallowRef<Project>()
const page = ref(0)
const hasNext = ref(false)
const loading = ref(true)
const error = ref('')
const writeForbidden = ref(false)
const canWrite = computed(() => props.org.role_type === 'owner' && !writeForbidden.value)
const busy = ref(false)
const newName = ref('')
const editID = ref('')
const editedName = ref('')
const renameError = ref('')
let revision = 0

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
  hasNext.value = false
  page.value = index
  try {
    // 多读一条判断是否还有下一页，避免整页恰好填满时显示空白尾页。
    const url = props.projectId ? api + '/' + encodeURIComponent(props.projectId) :
      api + '?limit=' + (pageSize + 1) + '&offset=' + index * pageSize
    const res = await props.request(url, { signal: scope.signal })
    const data = await res.json()
    if (current !== revision) return
    if (props.projectId) {
      if (!isProject(data) || data.id.toLowerCase() !== props.projectId) throw new Error()
      detail.value = data
    } else {
      if (!Array.isArray(data) || !data.every(isProject)) throw new Error()
      projects.value = data.slice(0, pageSize)
      hasNext.value = data.length > pageSize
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
    await props.request(url, { method: id ? 'PATCH' : 'POST', body: { name }, signal: scope.signal })
    if (scope.signal.aborted) return
    editID.value = ''
    if (!id) newName.value = ''
    message.success(id ? '项目名称已更新。' : '项目已创建。')
    await load(id ? page.value : 0)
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
  <header class="project-heading">
    <div><p class="project-org-name">{{ org.name }}</p><h1>{{ projectId ? '项目详情' : '项目列表' }}</h1></div>
    <a v-if="projectId" class="secondary project-entry" :href="listHref" @click="emit('navigate', $event)">返回项目列表</a>
  </header>
  <p v-if="loading" class="work-panel work-empty detail" role="status">正在加载项目…</p>
  <div v-else-if="error" class="work-panel work-error">
    <p class="message error" role="alert">{{ error }}</p>
    <button class="secondary" type="button" @click="load()">重新加载项目</button>
  </div>
  <template v-else-if="detail">
    <section class="work-panel project-detail" aria-label="项目基本信息">
      <h2>{{ detail.name }}</h2>
      <dl>
        <dt>项目 ID</dt><dd class="mono">{{ detail.id }}</dd>
        <dt>项目名称</dt><dd>{{ detail.name }}</dd>
        <dt>所属组织</dt><dd>{{ org.name }} <span class="detail mono">{{ detail.organisation_id }}</span></dd>
        <dt>创建时间</dt><dd><time :datetime="detail.created_at">{{ dateTime(detail.created_at) }}</time></dd>
        <dt>更新时间</dt><dd><time :datetime="detail.updated_at">{{ dateTime(detail.updated_at) }}</time></dd>
      </dl>
      <button v-if="canWrite" :id="'rename-' + detail.id" class="secondary" type="button" aria-haspopup="dialog" @click="edit(detail)">改名</button>
    </section>
    <EndpointPanel :key="detail.id" :collection="api + '/' + encodeURIComponent(detail.id) + '/endpoints'"
      :project-id="detail.id" :owner="canWrite" :request="request" />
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
      <nav v-if="page > 0 || hasNext" class="project-pages" aria-label="项目分页">
        <button class="secondary" type="button" :disabled="busy || page === 0" @click="turnPage(page - 1)">上一页</button>
        <span>第 {{ page + 1 }} 页</span>
        <button class="secondary" type="button" :disabled="busy || !hasNext" @click="turnPage(page + 1)">下一页</button>
      </nav>
    </section>
  </template>
  <FormDialog v-if="editID && canWrite" title="项目改名" :busy="busy" :error="renameError" @cancel="cancelEdit">
    <ProjectNameForm v-model="editedName" rename :busy="busy" @save="save($event, editID)" @cancel="cancelEdit" />
  </FormDialog>
</template>
