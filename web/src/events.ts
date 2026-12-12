import { onBeforeUnmount, ref, shallowRef } from 'vue'
import { errorMessage } from './organisations'
import { APIError } from './session'

export function eventError(cause: unknown) {
  if (cause instanceof APIError) {
    if (cause.status === 403) return '无操作权限。'
    if (cause.status === 404) return '资源不存在或不可访问。'
    if (cause.status === 409) return '此幂等键已用于其他内容，请检查事件数据或更换幂等键。'
    if (cause.status === 413) return '请求体不能超过 1 MiB。'
  }
  return errorMessage(cause)
}

export function validEventType(value: string) {
  return value.length > 0 && Array.from(value).length <= 100 && !/[\0*]/.test(value)
}

// 调用前用 JSON.parse 校验语法。仅调整字符串外的空白，保留原始数字、转义和字段顺序。
export function formatData(source: string, fromDetail = false) {
  const tokens = source.match(/"(?:[^"\\]|\\.)*"|[{}\[\],:]|[^\s{}\[\],:"]+/g)
  if (!tokens) throw new Error()
  // 详情的其他顶层字段均为标量，data 是其中唯一的对象。
  const start = fromDetail ? tokens.findIndex((t, i) => t === '"data"' && tokens[i + 1] === ':') + 2 : 0
  if (tokens[start] !== '{') throw new Error()
  let depth = 0
  let output = ''
  for (let i = start; i < tokens.length; i++) {
    const token = tokens[i]
    const previous = i === start ? undefined : tokens[i - 1]
    const closing = token === '}' || token === ']'
    const afterOpen = previous === '{' || previous === '['
    if (closing) depth--
    if (previous === ':') output += ' '
    else if (previous === ',' || closing !== afterOpen) output += '\n' + '  '.repeat(Math.min(depth, 20))
    output += token
    if (token === '{' || token === '[') depth++
    if (!depth) break
  }
  return output
}

// 详情请求独立于列表，返回时保留列表页码，关闭或切换记录时丢弃迟到结果。
export function useEventDetail<Detail extends { id: string }>(
  get: (id: string, signal: AbortSignal) => Promise<Detail>,
  valid: (item: Detail) => boolean,
) {
  const selected = ref('')
  const detail = shallowRef<Detail>()
  const detailError = ref('')
  let reading: AbortController | undefined

  function closeDetail() {
    reading?.abort()
    selected.value = ''
    detail.value = undefined
    detailError.value = ''
  }

  async function readDetail(id: string) {
    closeDetail()
    selected.value = id
    reading = new AbortController()
    const { signal } = reading
    try {
      const item = await get(id, signal)
      if (signal.aborted) return
      if (!valid(item) || item.id !== id) throw new Error()
      detail.value = item
    } catch (cause) {
      if (!signal.aborted && !(cause instanceof APIError && cause.status === 401)) detailError.value = eventError(cause)
    }
  }
  onBeforeUnmount(() => reading?.abort())
  return { selected, detail, detailError, readDetail, closeDetail }
}
