<script setup lang="ts">
import { onBeforeUnmount } from 'vue'
import Icon from './Icon.vue'
import { currentMessage, message, messageTarget } from './message'

const icons = { success: 'check', error: 'alert', info: 'info' } as const

onBeforeUnmount(message.clear)
</script>

<template>
  <Teleport :to="messageTarget ?? 'body'">
    <div v-if="currentMessage" class="message-host">
      <div class="notice-card" :class="currentMessage.kind">
        <span class="notice-icon" aria-hidden="true"><Icon :name="icons[currentMessage.kind]" /></span>
        <span class="notice-text" :role="currentMessage.kind === 'error' ? 'alert' : 'status'">{{ currentMessage.text }}</span>
        <button class="notice-close" type="button" aria-label="关闭提示" @click="message.clear">
          <Icon name="x" />
        </button>
      </div>
    </div>
  </Teleport>
</template>

<style scoped>
.message-host {
  position: fixed;
  z-index: 100;
  inset: calc(var(--nav-height, 68px) + 12px) 12px auto;
  display: flex;
  justify-content: center;
  pointer-events: none;
}
.notice-card {
  --notice-color: #375c9f;
  --notice-tint: #edf3ff;
  display: flex;
  align-items: center;
  gap: 10px;
  max-width: min(100%, 34rem);
  padding: 9px 10px 9px 13px;
  border: 1px solid #dce0e5;
  border-radius: 11px;
  background: #fff;
  color: #252b35;
  box-shadow: 0 5px 20px #17203016, 0 1px 3px #1720300d;
  pointer-events: auto;
}
.notice-card.success { --notice-color: #197651; --notice-tint: #e6f5ec; pointer-events: none; }
.notice-close { pointer-events: auto; }
.detail-drawer .message-host { inset: auto 12px 78px; }
.notice-card.error { --notice-color: #aa3b3b; --notice-tint: #fceeee; }
.notice-icon, .notice-close {
  display: grid;
  flex: none;
  place-items: center;
}
.notice-icon {
  width: 24px;
  height: 24px;
  border-radius: 50%;
  background: var(--notice-tint);
  color: var(--notice-color);
}
.notice-icon :deep(svg), .notice-close :deep(svg) { width: 15px; height: 15px; }
.notice-text { min-width: 0; font-size: 0.9rem; line-height: 1.5; overflow-wrap: anywhere; }
.notice-close {
  width: 28px;
  height: 28px;
  margin-inline-start: 4px;
  padding: 0;
  border: 0;
  border-radius: 5px;
  background: transparent;
  color: #626a77;
}
.notice-close:hover, .notice-close:focus-visible { background: #f1f2f5; color: #252b35; }
</style>
