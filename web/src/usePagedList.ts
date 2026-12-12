import { onBeforeUnmount, ref, shallowRef, watch } from 'vue'
import { APIError } from './session'

// 总数与当前页来自同一份查询快照，包含全部符合筛选条件的记录。
export function readTotal(response: Response) {
  const raw = response.headers.get('X-Total-Count')
  if (!raw || !/^\d+$/.test(raw) || !Number.isSafeInteger(Number(raw))) throw new Error('分页总数无效')
  return Number(raw)
}

// 直接测量表头和分页栏之间的空间，行高由当前断点的样式决定。
export function usePagedList<Row>(
  list: (query: URLSearchParams, signal: AbortSignal) => Promise<Response>,
  valid: (row: Row) => boolean,
  problem: (cause: unknown) => string,
) {
  const viewport = ref<HTMLElement>()
  const rows = shallowRef<Row[]>([])
  const page = ref(0)
  const pageSize = ref(0)
  const loading = ref(true)
  const total = ref(0)
  const error = ref('')
  let reading: AbortController | undefined
  let resizeTimer: number | undefined

  async function readPage(index = page.value) {
    const size = pageSize.value
    if (!size) return
    reading?.abort()
    reading = new AbortController()
    const { signal } = reading
    page.value = index
    loading.value = true
    error.value = ''
    try {
      const query = new URLSearchParams({ limit: String(size), offset: String(index * size) })
      const response = await list(query, signal)
      const items = await response.json()
      if (signal.aborted) return
      if (!Array.isArray(items) || !items.every(valid)) throw new Error()
      total.value = readTotal(response)
      // 若两次请求间记录减少，跳回仍有数据的最后一页。
      if (total.value && index * size >= total.value) {
        await readPage(Math.ceil(total.value / size) - 1)
        return
      }
      if (!total.value) page.value = 0
      rows.value = items
      if (viewport.value) viewport.value.scrollTop = 0
    } catch (cause) {
      if (!signal.aborted && !(cause instanceof APIError && cause.status === 401)) {
        total.value = 0
        error.value = problem(cause)
      }
    } finally {
      if (!signal.aborted) loading.value = false
    }
  }

  const observer = new ResizeObserver(([entry]) => {
    window.clearTimeout(resizeTimer)
    const { width, height } = entry.contentRect
    if (!width || !height || entry.target !== viewport.value) return
    const rowHeight = parseFloat(getComputedStyle(entry.target).getPropertyValue('--row-height')) || 52
    const size = Math.max(1, Math.min(100, Math.floor(height / rowHeight)))
    if (size === pageSize.value) return
    // 连续缩放时只请求最终尺寸，让原页首条记录仍在新页内。
    function resize() {
      const first = page.value * pageSize.value
      pageSize.value = size
      void readPage(Math.floor(first / size))
    }
    if (!pageSize.value) resize()
    else resizeTimer = window.setTimeout(resize, 90)
  })

  watch(viewport, element => {
    window.clearTimeout(resizeTimer)
    observer.disconnect()
    if (element) observer.observe(element)
  }, { flush: 'post' })
  onBeforeUnmount(() => {
    window.clearTimeout(resizeTimer)
    observer.disconnect()
    reading?.abort()
  })
  return { viewport, rows, loading, error, page, pageSize, total, readPage }
}
