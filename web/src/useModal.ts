import { onBeforeUnmount, onMounted, ref } from 'vue'
import { messageTarget } from './message'

// 编辑弹窗可以在抽屉上打开。关闭时将消息和焦点交还上一层。
export function useModal() {
  const dialog = ref<HTMLDialogElement>()
  let previous: HTMLDialogElement | undefined
  onMounted(() => {
    previous = messageTarget.value
    dialog.value?.showModal()
    messageTarget.value = dialog.value
  })
  onBeforeUnmount(() => {
    dialog.value?.close()
    if (messageTarget.value === dialog.value) messageTarget.value = previous?.open ? previous : undefined
  })
  return dialog
}
