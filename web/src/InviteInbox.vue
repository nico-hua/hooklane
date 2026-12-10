<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, reactive, ref } from 'vue'
import { errorMessage, needsRefresh, useAccountList, type Invitation } from './organisations'
import type { SessionRequest } from './session'

const props = defineProps<{ request: SessionRequest }>()
const emit = defineEmits<{ organisationsChanged: [] }>()
const path = '/v1/me/organisation-invites'
const { items: invitations, loading, error, refresh } = useAccountList<Invitation>(props.request, path)
const open = ref(false)
const container = ref<HTMLElement>()
const trigger = ref<HTMLButtonElement>()
const heading = ref<HTMLHeadingElement>()
const pending = reactive(new Set<string>())
const feedback = ref('')
const failed = ref(false)
const countLabel = computed(() => error.value ? '通知（加载失败）' :
  loading.value ? '通知（加载中）' : '通知（' + invitations.value.length + ' 条待处理邀请）')

function toggle() {
  open.value = !open.value
  if (open.value) {
    feedback.value = ''
    void refresh()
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

async function respond(invite: Invitation, action: 'accept' | 'decline', event: Event) {
  if (pending.has(invite.id)) return
  const row = (event.currentTarget as HTMLElement).closest('li')
  pending.add(invite.id)
  failed.value = false
  feedback.value = ''
  try {
    await props.request(path + '/' + encodeURIComponent(invite.id) + '/' + action, {})
    failed.value = false
    feedback.value = action === 'accept' ? '已加入「' + invite.organisation_name + '」。' : '已拒绝「' + invite.organisation_name + '」的邀请。'
    if (action === 'accept') emit('organisationsChanged')
    await refresh()
  } catch (cause) {
    failed.value = true
    feedback.value = errorMessage(cause)
    if (needsRefresh(cause)) {
      emit('organisationsChanged')
      await refresh()
    }
  } finally {
    pending.delete(invite.id)
    await nextTick()
    if (open.value && row && !row.isConnected && document.activeElement === document.body) heading.value?.focus()
  }
}

onMounted(() => document.addEventListener('pointerdown', outside))
onBeforeUnmount(() => document.removeEventListener('pointerdown', outside))
</script>

<template>
  <div ref="container" class="inbox" @keydown.esc.stop="close">
    <button ref="trigger" type="button" class="inbox-trigger" :aria-label="countLabel"
      :aria-expanded="open" aria-controls="inbox-panel" @click="toggle">
      通知 <span class="count">{{ error ? '!' : loading ? '…' : invitations.length }}</span>
    </button>
    <section v-show="open" id="inbox-panel" class="inbox-panel" aria-labelledby="inbox-heading">
      <h2 id="inbox-heading" ref="heading" tabindex="-1">组织邀请</h2>
      <p v-if="feedback" :class="['message', { error: failed }]" :role="failed ? 'alert' : 'status'">{{ feedback }}</p>
      <p v-if="error" class="message error" role="alert">{{ error }}
        <button class="quiet" type="button" @click="refresh">重新加载邀请</button>
      </p>
      <p v-else-if="loading" class="detail" role="status">正在加载邀请…</p>
      <p v-else-if="!invitations.length" class="detail">暂无待处理邀请。</p>
      <ul v-if="invitations.length" class="invitation-list">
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
