export interface Endpoint {
  id: string
  project_id: string
  name: string
  target_url: string
  description: string
  signing_enabled: boolean
  max_concurrency: number
  rate_limit: number
  rate_limit_burst: number
  circuit_breaker_enabled: boolean
  status: 'active' | 'disabled'
  created_at: string
  updated_at: string
}

// 端点创建和历史端点初始化共用一次性响应字段，禁止合并到列表或详情中。
export interface IssuedSecret {
  id: string
  signing_enabled: true
  secret: string
}

export function readSecret(value: IssuedSecret, id: string) {
  if (!value || value.id !== id || value.signing_enabled !== true || typeof value.secret !== 'string' ||
    !/^whsec_[A-Za-z0-9_-]{43}$/.test(value.secret)) throw new Error('未取得有效的签名密钥')
  return value.secret
}

export type EndpointChanges = Partial<Pick<Endpoint,
  'name' | 'target_url' | 'description' | 'status' | 'max_concurrency' | 'rate_limit' | 'rate_limit_burst' | 'circuit_breaker_enabled'>>

export interface CircuitBreakerStatus {
  enabled: boolean
  state: 'closed' | 'open' | 'half_open'
  total_requests: number
  success_count: number
  failure_count: number
  failure_rate: number
  open_until: string | null
}

export const concurrencyLimit = 2_147_483_647

export function validConcurrency(value: number) {
  return Number.isInteger(value) && value > 0 && value <= concurrencyLimit
}

export const maxRateValue = 10000

export function validRateValue(value: number) {
  return Number.isInteger(value) && value > 0 && value <= maxRateValue
}

export function validTargetURL(value: string) {
  if (!/^https?:\/\//i.test(value) || /[#\s\\]/u.test(value) || Array.from(value).length > 2048) return false
  try {
    const authority = value.slice(value.indexOf('//') + 2).split(/[/?]/, 1)[0]
    return !!authority && !authority.includes('@') && !!new URL(value).hostname
  } catch {
    return false
  }
}
