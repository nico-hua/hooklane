export interface User { id: string; email: string; created_at: string }

export class APIError extends Error {
  constructor(readonly status: number, readonly code: string) {
    super(code)
  }
}

export type SessionRequest = (path: string, options?: { method: 'POST' | 'DELETE'; body?: unknown }) => Promise<Response>

export function sessionRequest(token: string, signal: AbortSignal, unauthorized: (code: string) => void): SessionRequest {
  return async (path, options) => {
    const headers = new Headers({ Authorization: 'Bearer ' + token })
    if (options?.body !== undefined) headers.set('Content-Type', 'application/json')
    const response = await fetch(path, {
      method: options?.method ?? 'GET',
      headers,
      body: JSON.stringify(options?.body),
      cache: 'no-store',
      signal: AbortSignal.any([signal, AbortSignal.timeout(10000)]),
    })
    if (!response.ok) {
      const body = await response.json().catch(() => null)
      const code = typeof body?.code === 'string' ? body.code : ''
      if (response.status === 401 && !signal.aborted) unauthorized(code)
      throw new APIError(response.status, code)
    }
    return response
  }
}
