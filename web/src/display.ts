import { message } from './message'

const formatter = new Intl.DateTimeFormat('sv-SE', {
  year: 'numeric', month: '2-digit', day: '2-digit',
  hour: '2-digit', minute: '2-digit', second: '2-digit', hourCycle: 'h23',
})

export function localTime(value: string) {
  const date = new Date(value)
  return Number.isNaN(date.getTime()) ? '—' : formatter.format(date)
}

export async function copyText(value: string, label: string) {
  try {
    await navigator.clipboard.writeText(value)
    message.success(label + ' 已复制。')
  } catch {
    message.error('无法访问剪贴板，请选中内容后复制。')
  }
}
