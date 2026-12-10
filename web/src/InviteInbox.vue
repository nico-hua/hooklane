<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, reactive, ref } from 'vue'
import Icon from './Icon.vue'
import { message } from './message'
import { errorMessage, needsRefresh, useAccountList, type Invitation } from './organisations'
import { APIError, type SessionRequest } from './session'

const props = defineProps<{ request: SessionRequest }>()
const emit = defineEmits<{ organisationsChanged: [] }>()
const path = '/v1/me/organisation-invites'
const { items: invitations, loading, error, refresh } = useAccountList<Invitation>(props.request, path)
const open = ref(false)
const container = ref<HTMLElement>()
const trigger = ref<HTMLButtonElement>()
const heading = ref<HTMLHeadingElement>()
const pending = reactive(new Set<string>())
let disposed = false
const countLabel = computed(() => error.value ? '通知（加载失败）' :
  loading.value ? '通知（加载中）' : '通知（' + invitations.value.length + ' 条待处理邀请）')

function toggle() {
  open.value = !open.value
  if (open.value) {
    void refresh()
    void nextTick(() => {
      if (open.value) heading.value?.focus()
    })
  }
}

function close() {
  if (!open.value) return
  open.value = false
  trigger.value?.focus()
}

function outside(event: PointerEvent) {
  if (event.target instanceof Node && !container.value?.contains(event.target)) open.value = false
}

function focusLeft(event: FocusEvent) {
  if (event.relatedTarget instanceof Node && !container.value?.contains(event.relatedTarget)) open.value = false
}

async function respond(invite: Invitation, action: 'accept' | 'decline', event: Event) {
  if (pending.has(invite.id)) return
  const row = (event.currentTarget as HTMLElement).closest('li')
  pending.add(invite.id)
  try {
    await props.request(path + '/' + encodeURIComponent(invite.id) + '/' + action, { method: 'POST' })
    if (disposed) return
    if (action === 'accept') {
      message.success('已加入「' + invite.organisation_name + '」。')
      emit('organisationsChanged')
    } else {
      message.info('已拒绝「' + invite.organisation_name + '」的邀请。')
    }
    await refresh()
  } catch (cause) {
    if (disposed || (cause instanceof APIError && cause.status === 401) ||
      (cause instanceof DOMException && cause.name === 'AbortError')) return
    message.error(errorMessage(cause))
    if (needsRefresh(cause)) {
      emit('organisationsChanged')
      await refresh()
    }
  } finally {
    pending.delete(invite.id)
    await nextTick()
    if (!disposed && open.value && row && !row.isConnected && document.activeElement === document.body) heading.value?.focus()
  }
}

onMounted(() => document.addEventListener('pointerdown', outside))
onBeforeUnmount(() => {
  disposed = true
  document.removeEventListener('pointerdown', outside)
})
</script>

<template>
  <div ref="container" class="inbox" @keydown.esc.stop="close" @focusout="focusLeft">
    <button ref="trigger" type="button" class="inbox-trigger" :aria-label="countLabel"
      :aria-expanded="open" aria-controls="inbox-panel" @click="toggle">
      <Icon name="bell" aria-hidden="true" /><span>通知</span>
      <span v-if="!error && invitations.length > 0" class="inbox-count" aria-hidden="true">{{ invitations.length }}</span>
    </button>
    <section v-show="open" id="inbox-panel" class="inbox-panel" aria-labelledby="inbox-heading">
      <div class="inbox-header">
        <h2 id="inbox-heading" ref="heading" tabindex="-1">组织邀请</h2>
        <button type="button" class="inbox-close" aria-label="关闭通知" @click="close"><Icon name="x" aria-hidden="true" /></button>
      </div>
      <div v-if="error" class="inbox-state inbox-error">
        <p role="alert">{{ error }}</p>
        <button class="secondary" type="button" @click="refresh">重新加载邀请</button>
      </div>
      <p v-else-if="loading && !invitations.length" class="inbox-state" role="status">正在加载邀请…</p>
      <div v-else-if="!invitations.length" class="inbox-state">
        <span class="empty-icon"><Icon name="mail" aria-hidden="true" /></span>
        <p>暂无待处理邀请。</p>
      </div>
      <ul v-else class="invitation-list">
        <li v-for="invite in invitations" :key="invite.id" class="invitation-row">
          <h3>{{ invite.organisation_name }}</h3>
          <p>邀请人 <span>{{ invite.inviter_email }}</span></p>
          <p>到期时间 <time :datetime="invite.expires_at">{{ new Date(invite.expires_at).toLocaleString('zh-CN') }}</time></p>
          <div class="invite-actions">
            <button class="action" type="button" :disabled="pending.has(invite.id)" @click="respond(invite, 'accept', $event)">接受</button>
            <button class="secondary" type="button" :disabled="pending.has(invite.id)" @click="respond(invite, 'decline', $event)">拒绝</button>
          </div>
        </li>
      </ul>
    </section>
  </div>
</template>

<style scoped>
.inbox { position: relative; }
.inbox-trigger, .inbox-close {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  color: var(--navy);
  background: var(--surface);
  cursor: pointer;
}
.inbox-trigger {
  gap: 7px;
  min-height: 38px;
  padding: 7px 12px;
  border: 1px solid var(--line);
  border-radius: 8px;
  font: inherit;
  font-size: .875rem;
  font-weight: 600;
  white-space: nowrap;
}
.inbox-trigger svg { width: 17px; height: 17px; color: var(--blue); }
.inbox-trigger:hover, .inbox-trigger[aria-expanded="true"] {
  color: var(--blue);
  border-color: #b8cbef;
  background: #f3f7ff;
}
.inbox-count {
  display: inline-grid;
  place-items: center;
  min-width: 18px;
  height: 18px;
  padding: 0 4px;
  border-radius: 10px;
  background: var(--blue);
  color: #fff;
  font-size: .68rem;
  font-variant-numeric: tabular-nums;
}
.inbox-panel {
  position: absolute;
  z-index: 20;
  inset-block-start: calc(100% + 10px);
  inset-inline-end: 0;
  width: min(368px, calc(100vw - 24px));
  max-height: min(65dvh, 32rem);
  overflow: auto;
  overscroll-behavior: contain;
  border: 1px solid var(--line);
  border-radius: 14px;
  box-shadow: 0 14px 42px rgb(24 49 92 / 14%);
  background: var(--surface);
  color: var(--text);
  text-align: start;
}
.inbox-header {
  position: sticky;
  top: 0;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 12px 14px 12px 18px;
  border-bottom: 1px solid var(--line);
  background: var(--surface);
}
.inbox-header h2 { margin: 0; color: var(--navy); font-size: 1rem; }
.inbox-close { width: 34px; height: 34px; padding: 0; border: 0; border-radius: 7px; color: var(--muted); }
.inbox-close svg { width: 18px; height: 18px; }
.inbox-close:hover { background: var(--canvas); color: var(--navy); }
.inbox :focus-visible { outline: 2px solid var(--blue); outline-offset: 2px; }
.inbox-state { display: grid; justify-items: center; gap: 12px; margin: 0; padding: 26px 18px; color: var(--muted); font-size: .875rem; text-align: center; }
.inbox-state p { margin: 0; }
.inbox-error p { color: var(--danger); }
.empty-icon { display: grid; place-items: center; width: 40px; height: 40px; border-radius: 12px; background: #edf3ff; color: var(--blue); }
.empty-icon svg { width: 20px; height: 20px; }
.invitation-list { list-style: none; margin: 0; padding: 0; }
.invitation-row { padding: 16px 18px; overflow-wrap: anywhere; }
.invitation-row + .invitation-row { border-top: 1px solid var(--line); }
.invitation-row h3 { margin: 0 0 8px; color: var(--navy); font-size: .96rem; }
.invitation-row p { margin: 4px 0; color: var(--muted); font-size: .8rem; line-height: 1.5; }
.invitation-row p span { color: var(--text); }
.invite-actions { display: flex; flex-wrap: wrap; gap: 8px; margin-top: 13px; }
.invite-actions button { min-height: 34px; }
@media (max-width: 560px) {
  .inbox-panel { position: fixed; inset-inline: 12px; inset-block-start: auto; margin-block-start: 8px; width: auto; }
}
</style>
