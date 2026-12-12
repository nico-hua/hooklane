export interface User { id: string; email: string; created_at: string }

export class APIError extends Error {
  constructor(readonly status: number, readonly code: string) {
    super(code)
  }
}

export type SessionRequest = (path: string, options?: {
  method?: 'POST' | 'PATCH' | 'DELETE'
  // 业务数据允许大整数，已校验的 JSON 文本可直接提交，避免解析后再序列化时丢失精度。
  body?: object | string
  idempotencyKey?: string
  signal?: AbortSignal
}) => Promise<Response>

export function sessionRequest(token: string, signal: AbortSignal, unauthorized: (code: string) => void): SessionRequest {
  return async (path, options) => {
    const headers = new Headers({ Authorization: 'Bearer ' + token })
    if (options?.body !== undefined) headers.set('Content-Type', 'application/json')
    if (options?.idempotencyKey !== undefined) headers.set('Idempotency-Key', options.idempotencyKey)
    const signals = [signal, AbortSignal.timeout(10000)]
    if (options?.signal) signals.push(options.signal)
    const response = await fetch(path, {
      method: options?.method ?? 'GET',
      headers,
      body: typeof options?.body === 'string' ? options.body : JSON.stringify(options?.body),
      cache: 'no-store',
      signal: AbortSignal.any(signals),
    })
    if (!response.ok) {
      const body = await response.json().catch(() => null)
      const code = typeof body?.code === 'string' ? body.code : ''
      if (response.status === 401 && !signal.aborted && !options?.signal?.aborted) unauthorized(code)
      throw new APIError(response.status, code)
    }
    return response
  }
}
