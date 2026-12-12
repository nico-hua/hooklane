import { readonly, shallowRef } from 'vue'

type MessageKind = 'success' | 'error' | 'info'

const active = shallowRef<{ kind: MessageKind; text: string } | null>(null)
// 原生模态框进入浏览器顶层，消息需要和当前弹窗位于同一层才能操作。
export const messageTarget = shallowRef<HTMLDialogElement>()
export const currentMessage = readonly(active)
let timer: number | undefined

function cancelTimer() {
  window.clearTimeout(timer)
  timer = undefined
}

function clear() {
  cancelTimer()
  active.value = null
}

function show(kind: MessageKind, text: string) {
  cancelTimer()
  if (active.value?.kind !== kind || active.value.text !== text) {
    active.value = { kind, text }
  }
  if (kind === 'success') timer = window.setTimeout(clear, 3000)
}

export const message = {
  success(text: string) { show('success', text) },
  error(text: string) { show('error', text) },
  info(text: string) { show('info', text) },
  clear,
}
