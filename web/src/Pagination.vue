<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import Icon from './Icon.vue'

const props = defineProps<{ label: string; page: number; pageSize: number; total: number; disabled?: boolean }>()
const emit = defineEmits<{ change: [index: number] }>()
const pages = computed(() => props.pageSize ? Math.ceil(props.total / props.pageSize) : 0)
const current = computed(() => pages.value ? props.page + 1 : 0)
const input = ref<HTMLInputElement>()
const target = ref('')

function clearTarget() {
  target.value = ''
  input.value?.setCustomValidity('')
}

// 搜索、翻页或调整窗口后，旧页码可能已经超出新范围。
watch(() => [props.page, props.pageSize, props.total, props.disabled], clearTarget)

function jump() {
  if (props.disabled || pages.value < 2) return
  const value = target.value.trim()
  const number = Number(value)
  if (!/^\d+$/.test(value) || !Number.isSafeInteger(number) || number < 1 || number > pages.value) {
    input.value?.setCustomValidity('请输入 1 至 ' + pages.value + ' 之间的整数页码。')
    input.value?.reportValidity()
    input.value?.select()
    return
  }
  clearTarget()
  if (number !== current.value) emit('change', number - 1)
}
</script>

<template>
  <nav class="data-pagination" :aria-label="label + '分页'">
    <div class="page-bar">
      <div class="page-summary">共 {{ total }} 条<span aria-hidden="true">·</span>每页 {{ pageSize || '—' }} 条</div>
      <button type="button" class="secondary" aria-label="上一页" :disabled="disabled || current <= 1" @click="emit('change', page - 1)">
        <Icon name="chevron-left" /><span>上一页</span>
      </button>
      <div class="page-count" aria-live="polite" aria-atomic="true">
        <span>第 <strong>{{ current }}</strong> 页</span><span aria-hidden="true">/</span>共 {{ pages }} 页
      </div>
      <button type="button" class="secondary" aria-label="下一页" :disabled="disabled || current >= pages" @click="emit('change', page + 1)">
        <span>下一页</span><Icon name="chevron-right" />
      </button>
      <form novalidate @submit.prevent="jump">
        <input ref="input" v-model="target" type="text" inputmode="numeric" autocomplete="off" enterkeyhint="go"
          aria-label="跳转页码" placeholder="页码" :disabled="disabled || pages < 2" @input="input?.setCustomValidity('')">
        <button type="submit" class="secondary jump" :disabled="disabled || pages < 2">跳转</button>
      </form>
    </div>
  </nav>
</template>

<style scoped>
.data-pagination {
  container-type: inline-size;
  border-top: 1px solid var(--line);
  font-size: .84rem;
  color: var(--muted);
  font-variant-numeric: tabular-nums;
}
.page-bar, .page-count, .page-summary, form { display: flex; align-items: center; gap: 8px; }
.page-bar { min-height: 61px; gap: 14px; white-space: nowrap; }
.page-summary { margin-right: auto; }
.page-summary span, .page-count > span[aria-hidden] { color: #9baac0; }
.page-count span:first-child { color: var(--text); }
.page-count strong { font-weight: 650; color: var(--blue); }
.page-bar button, .page-bar input { height: 34px; font-size: inherit; border-radius: 7px; }
.page-bar button { padding: 0 11px; gap: 4px; }
.page-bar .jump { color: var(--blue); background: #f2f6ff; border-color: #d7e2ff; }
.page-bar .jump:hover:enabled { background: #e3ecff; }
.page-bar :disabled { opacity: 1; color: #8492a7; background: #f7f9fc; border-color: #e4ebf4; }
form { border-left: 1px solid var(--line); padding-left: 16px; }
.page-bar input { width: 62px; padding: 4px; text-align: center; }
.page-bar input:invalid { border-color: var(--danger); }

/* 投递抽屉比页面窄，按分页栏自身的宽度收起按钮文字。 */
@container (max-width: 640px) {
  .page-bar { min-height: 52px; gap: 8px; font-size: .8rem; }
  .page-bar button { padding-inline: 8px; }
  .page-bar button span { display: none; }
  .page-count, .page-summary, form { gap: 5px; }
  form { padding-left: 8px; }
  .page-bar input { width: 50px; }
}
@container (max-width: 460px) {
  .page-bar { display: grid; grid-template-columns: auto auto 1fr; padding-block: 7px; gap: 6px; }
  .page-summary { grid-area: 1 / 1 / 2 / 3; }
  .page-count { grid-area: 1 / 3; justify-self: end; }
  .page-bar button span { display: inline; }
  .page-bar button { padding-inline: 6px; }
  .page-bar button svg { display: none; }
  form { padding: 0; border: 0; justify-self: end; }
}
@media (max-height: 540px) {
  .page-bar { min-height: 39px; }
  .page-bar button, .page-bar input { height: 30px; }
}
</style>
