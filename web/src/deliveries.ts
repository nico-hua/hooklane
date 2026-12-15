export const deliveryStates = {
  pending: '等待投递', processing: '投递中', retry_scheduled: '等待重试', succeeded: '投递成功', dead_letter: '死信',
} as const

export const attemptStates = {
  processing: '投递中', succeeded: '投递成功', failed: '投递失败', unknown: '结果未知',
} as const

export interface DeliverySummary {
  id: string
  event_id: string
  endpoint_id: string
  endpoint_name: string
  subscription_id: string
  target_url: string
  status: keyof typeof deliveryStates
  created_at: string
  updated_at: string
}

export interface Delivery extends DeliverySummary {
  event_type: string
  generation: number
  retry_count: number
  next_retry_at: string | null
}

export interface Attempt {
  id: string
  delivery_id: string
  generation: number
  attempt_number: number
  status: keyof typeof attemptStates
  http_status_code: number | null
  response_body: string | null
  error_message: string | null
  duration_ms: number | null
  started_at: string
  completed_at: string | null
}

export function validSummary(row: DeliverySummary) {
  return typeof row?.id === 'string' && typeof row.event_id === 'string' && typeof row.endpoint_id === 'string' &&
    typeof row.endpoint_name === 'string' && typeof row.subscription_id === 'string' && typeof row.target_url === 'string' &&
    Object.hasOwn(deliveryStates, row.status) && typeof row.created_at === 'string' && typeof row.updated_at === 'string'
}

export function validDelivery(row: Delivery) {
  return validSummary(row) && typeof row.event_type === 'string' && Number.isInteger(row.generation) && row.generation > 0 &&
    Number.isInteger(row.retry_count) && row.retry_count >= 0 && (row.next_retry_at === null || typeof row.next_retry_at === 'string')
}
