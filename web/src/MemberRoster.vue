<script setup lang="ts">
import { nextTick, onBeforeUnmount, ref, shallowRef, watch } from 'vue'
import Icon from './Icon.vue'
import { message } from './message'
import { errorMessage, useAccountList, type Organisation } from './organisations'
import { APIError, type SessionRequest } from './session'

interface Member { user_id: string; email: string; role_type: Organisation['role_type'] }

const props = defineProps<{ organisation: Organisation; request: SessionRequest; checkingAccess: boolean }>()
const emit = defineEmits<{ accessChanged: [] }>()
const path = '/v1/organisations/' + encodeURIComponent(props.organisation.id) + '/members'
const { items: members, loading, error, refresh } = useAccountList<Member>(props.request, path, cause => {
  if (cause instanceof APIError && (cause.status === 403 || cause.status === 404)) emit('accessChanged')
})
const pending = ref('')
const selected = shallowRef<Member>()
const dialog = ref<HTMLDialogElement>()
const refreshButton = ref<HTMLButtonElement>()
let active = true

function canRemove(member: Member) {
  return !pending.value && !loading.value && !error.value && !props.checkingAccess
    && props.organisation.role_type === 'owner' && member.role_type === 'member'
}

async function openConfirmation(member: Member) {
  if (!canRemove(member)) return
  selected.value = member
  await nextTick()
  if (active && canRemove(member)) dialog.value?.showModal()
}

function clearSelection() {
  if (!dialog.value?.open) selected.value = undefined
}

async function remove() {
  const member = selected.value
  dialog.value?.close()
  if (!member || !canRemove(member)) return
  pending.value = member.user_id
  try {
    await props.request(path + '/' + encodeURIComponent(member.user_id), { method: 'DELETE' })
    if (!active) return
    message.success('成员已移除。')
  } catch (cause) {
    if (!active || (cause instanceof APIError && cause.status === 401) || (cause instanceof DOMException && cause.name === 'AbortError')) return
    if (cause instanceof APIError && cause.status === 403) emit('accessChanged')
    message.error(cause instanceof APIError && cause.code === 'not_found' ? '该成员或组织已不存在。' : errorMessage(cause))
  }
  await refresh()
  pending.value = ''
  await nextTick()
  if (active && document.activeElement === document.body) refreshButton.value?.focus()
}

watch(() => props.checkingAccess, checking => {
  if (checking && dialog.value?.open) dialog.value.close()
})
onBeforeUnmount(() => {
  active = false
  if (dialog.value?.open) dialog.value.close()
})
</script>

<template>
  <section class="member-roster" :aria-labelledby="'members-' + organisation.id">
    <div class="roster-heading">
      <div class="roster-title"><Icon name="users" /><h3 :id="'members-' + organisation.id">组织成员</h3>
        <span v-if="!error && !loading && !checkingAccess" class="roster-count">{{ members.length }}</span>
      </div>
      <button ref="refreshButton" class="roster-refresh" type="button" aria-label="刷新成员名单" title="刷新成员名单"
        :disabled="loading || checkingAccess || !!pending" @click="refresh"><Icon name="refresh" /><span>刷新</span></button>
    </div>
    <p v-if="loading || checkingAccess" class="roster-state detail" role="status">正在加载成员名单…</p>
    <p v-else-if="error" class="roster-state message error" role="alert">{{ error }}</p>
    <div v-else class="roster-table" :class="{ 'can-manage': organisation.role_type === 'owner' }">
      <div class="roster-columns" aria-hidden="true">
        <span>成员邮箱</span><span>角色</span><span v-if="organisation.role_type === 'owner'">操作</span>
      </div>
      <ul :aria-labelledby="'members-' + organisation.id" class="member-list">
        <li v-for="member in members" :key="member.user_id">
          <span class="member-email">{{ member.email }}</span>
          <span class="member-role" :class="{ 'owner-role': member.role_type === 'owner' }">{{ member.role_type === 'owner' ? '创建者' : '成员' }}</span>
          <button v-if="organisation.role_type === 'owner' && member.role_type === 'member'" class="remove-member"
            type="button" :disabled="!!pending" @click="openConfirmation(member)">{{ pending === member.user_id ? '移除中…' : '移除' }}</button>
        </li>
      </ul>
    </div>
    <dialog ref="dialog" class="remove-dialog" :aria-labelledby="'remove-title-' + organisation.id"
      :aria-describedby="'remove-target-' + organisation.id" @close="clearSelection">
      <span class="dialog-icon"><Icon name="trash" /></span>
      <h2 :id="'remove-title-' + organisation.id">移除成员</h2>
      <p :id="'remove-target-' + organisation.id">确定将 <strong>{{ selected?.email }}</strong> 移出「{{ organisation.name }}」吗？</p>
      <div class="dialog-actions">
        <button type="button" class="secondary" autofocus @click="dialog?.close()">取消</button>
        <button type="button" class="confirm-remove" @click="remove">确认移除</button>
      </div>
    </dialog>
  </section>
</template>
