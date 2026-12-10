import { onBeforeUnmount, onMounted, ref, shallowRef } from 'vue'
import { APIError, type SessionRequest } from './session'

export interface Organisation { id: string; name: string; role_type: 'owner' | 'member' }
export interface Invitation {
  id: string
  organisation_name: string
  inviter_email: string
  created_at: string
  expires_at: string
}

const messages: Record<string, string> = {
  owner_exists: '你已经创建了一个组织。',
  owner_protected: '不能移除组织创建者。',
  email_not_found: '该邮箱尚未注册。',
  self_invite: '不能邀请自己。',
  already_member: '该用户已经是组织成员。',
  invite_pending: '该用户已有待处理的邀请。',
  forbidden: '你没有权限执行此操作。',
  not_found: '组织或邀请已不存在。',
  invite_handled: '这条邀请已处理。',
  invite_expired: '这条邀请已过期。',
  invalid_input: '请检查填写的内容。',
}

export function errorMessage(error: unknown) {
  if (error instanceof APIError) return messages[error.code] ?? '服务暂时不可用，请重试。'
  return '请求未完成，请检查网络后重试。'
}

export function needsRefresh(error: unknown) {
  return !(error instanceof APIError) || [403, 404, 409, 410].includes(error.status)
}

export function useAccountList<T>(request: SessionRequest, path: string, onError?: (cause: unknown) => void) {
  const items = shallowRef<T[]>([])
  const loading = ref(true)
  const error = ref('')
  let version = 0
  let disposed = false

  async function refresh() {
    if (disposed) return
    const current = ++version
    loading.value = true
    error.value = ''
    try {
      const response = await request(path)
      const data = await response.json()
      if (!Array.isArray(data)) throw new Error()
      if (current === version) items.value = data
    } catch (cause) {
      if (current === version) {
        error.value = errorMessage(cause)
        onError?.(cause)
      }
    } finally {
      if (current === version) loading.value = false
    }
  }
  onMounted(refresh)
  onBeforeUnmount(() => {
    disposed = true
    ++version
  })
  return { items, loading, error, refresh }
}
