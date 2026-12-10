export interface Endpoint {
  id: string
  project_id: string
  name: string
  target_url: string
  description: string
  status: 'active' | 'disabled'
  created_at: string
  updated_at: string
}

export type EndpointChanges = Partial<Pick<Endpoint, 'name' | 'target_url' | 'description' | 'status'>>

export function validTargetURL(value: string) {
  if (!/^https?:\/\//i.test(value) || /[#\s\\]/u.test(value) || Array.from(value).length > 2048) return false
  try {
    const authority = value.slice(value.indexOf('//') + 2).split(/[/?]/, 1)[0]
    return !!authority && !authority.includes('@') && !!new URL(value).hostname
  } catch {
    return false
  }
}
