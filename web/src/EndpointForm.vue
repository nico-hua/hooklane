<script setup lang="ts">
import { computed, onMounted, ref, useId } from 'vue'
import StatusSwitch from './StatusSwitch.vue'
import { concurrencyLimit, maxRateValue, validConcurrency, validRateValue, validTargetURL, type Endpoint, type EndpointChanges } from './endpoints'

const props = defineProps<{ initial?: Endpoint; busy: boolean }>()
const emit = defineEmits<{ save: [changes: EndpointChanges]; cancel: [] }>()
const id = useId()
const field = ref<HTMLInputElement>()
const name = ref(props.initial?.name ?? '')
const concurrency = ref(props.initial?.max_concurrency ?? 2)
const target = ref(props.initial?.target_url ?? '')
const description = ref(props.initial?.description ?? '')
const protectedEndpoint = ref(props.initial?.circuit_breaker_enabled ?? false)
const limited = ref(!!props.initial?.rate_limit)
const rate = ref(props.initial?.rate_limit || 20)
const burst = ref(props.initial?.rate_limit_burst || 40)
const validLimits = computed(() => !limited.value || (validRateValue(rate.value) && validRateValue(burst.value)))
const normalizedName = computed(() => name.value.replace(/^\p{White_Space}+|\p{White_Space}+$/gu, ''))
const nameLength = computed(() => Array.from(normalizedName.value).length)
const validURL = computed(() => validTargetURL(target.value))
const descriptionLength = computed(() => Array.from(description.value).length)
const changes = computed<EndpointChanges>(() => {
  const data: EndpointChanges = {}
  if (normalizedName.value !== props.initial?.name) data.name = normalizedName.value
  if (concurrency.value !== props.initial?.max_concurrency) data.max_concurrency = concurrency.value
  if (target.value !== props.initial?.target_url) data.target_url = target.value
  if (description.value !== (props.initial?.description ?? '')) data.description = description.value
  const qps = limited.value ? rate.value : 0
  const capacity = limited.value ? burst.value : 0
  if (qps !== props.initial?.rate_limit) data.rate_limit = qps
  if (capacity !== props.initial?.rate_limit_burst) data.rate_limit_burst = capacity
  if (protectedEndpoint.value !== props.initial?.circuit_breaker_enabled) data.circuit_breaker_enabled = protectedEndpoint.value
  return data
})
const valid = computed(() => nameLength.value > 0 && nameLength.value <= 100 && validURL.value &&
  descriptionLength.value <= 500 && validConcurrency(concurrency.value) && validLimits.value && Object.keys(changes.value).length > 0)
onMounted(() => field.value?.focus())

function submit() {
  if (!props.busy && valid.value) emit('save', changes.value)
}
</script>

<template>
  <form class="endpoint-form" @submit.prevent="submit">
    <div class="endpoint-fields">
      <div>
        <label :for="id + '-name'">端点名称</label>
        <input :id="id + '-name'" ref="field" v-model="name" required :disabled="busy" autocomplete="off">
      </div>
      <div>
        <label :for="id + '-concurrency'">最大并发数</label>
        <input :id="id + '-concurrency'" v-model.number="concurrency" type="number" inputmode="numeric"
          min="1" :max="concurrencyLimit" step="1" required :disabled="busy" :aria-invalid="!validConcurrency(concurrency)"
          title="所有 Worker 同时向此端点发送的请求数上限，实际并发还受组织额度限制。">
      </div>
    </div>
    <small v-if="nameLength > 100" class="message error">端点名称最多 100 个字符。</small>
    <small v-if="!validConcurrency(concurrency)" class="message error" role="alert">最大并发数须为 1～{{ concurrencyLimit }} 的整数。</small>
    <label :for="id + '-url'">目标 URL</label>
    <input :id="id + '-url'" v-model="target" type="url" required :disabled="busy" placeholder="https://example.com/webhook" autocomplete="off">
    <small v-if="target && !validURL" class="message error">请填写有效的 HTTP 或 HTTPS 地址，最多 2048 个字符，请移除用户信息和片段标识。</small>
    <label :for="id + '-description'">描述</label>
    <textarea :id="id + '-description'" v-model="description" rows="2" :disabled="busy"></textarea>
    <small v-if="descriptionLength > 500" class="message error">描述最多 500 个字符。</small>
    <section class="rate-options" aria-label="限流配置">
      <div class="rate-heading">
        <strong>限流配置</strong>
        <StatusSwitch :status="limited ? 'active' : 'disabled'" label="启用限流" writable :busy="busy" @toggle="limited = !limited" />
      </div>
      <template v-if="limited">
        <div class="rate-inputs">
          <div>
            <label :for="id + '-rate'">每秒请求数 <span>QPS</span></label>
            <input :id="id + '-rate'" v-model.number="rate" type="number" inputmode="numeric" min="1" :max="maxRateValue" step="1"
              required :disabled="busy" :aria-invalid="!validRateValue(rate)">
          </div>
          <div>
            <label :for="id + '-burst'">突发容量</label>
            <input :id="id + '-burst'" v-model.number="burst" type="number" inputmode="numeric" min="1" :max="maxRateValue" step="1"
              required :disabled="busy" :aria-invalid="!validRateValue(burst)">
          </div>
        </div>
        <p v-if="validLimits">长期平均每秒允许 {{ rate }} 次请求，令牌充足时最多可突发 {{ burst }} 次。</p>
        <p v-else role="alert" class="rate-error">每秒请求数和突发容量均须为 1～{{ maxRateValue }} 的整数。</p>
      </template>
    </section>
    <section class="rate-options" aria-label="熔断保护">
      <div class="rate-heading">
        <strong>熔断保护</strong>
        <StatusSwitch :status="protectedEndpoint ? 'active' : 'disabled'" label="启用熔断" writable :busy="busy"
          @toggle="protectedEndpoint = !protectedEndpoint" />
      </div>
      <p>目标服务持续异常时自动暂停投递，冷却结束后用下一条投递探测是否恢复。</p>
    </section>
    <p v-if="!initial" class="detail">创建后会显示一次签名密钥，请及时保存到接收服务。</p>
    <div class="endpoint-actions">
      <button type="button" class="secondary" :disabled="busy" @click="emit('cancel')">取消</button>
      <button class="action" :disabled="busy || !valid">{{ initial ? '保存修改' : '保存端点' }}</button>
    </div>
  </form>
</template>

<style scoped>
.endpoint-fields { display: grid; grid-template-columns: minmax(0, 1fr) 9rem; gap: 12px; }
@media (max-width: 420px) {
  .endpoint-fields { grid-template-columns: minmax(0, 1fr); }
}
.rate-options { margin: 16px 0 10px; padding: 6px 14px; background: #f5f8ff; border: 1px solid #dce6f8; border-radius: 10px; }
.rate-options + .rate-options { margin-top: 10px; }
.rate-heading { display: flex; justify-content: space-between; align-items: center; font-size: .9rem; }
.rate-inputs { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 12px; margin-top: 6px; }
.rate-inputs span { font-size: .76rem; font-weight: 500; color: var(--muted); }
.rate-inputs input { width: 100%; min-width: 0; padding: 8px 10px; background: white; }
input[aria-invalid=true] { border-color: var(--danger); }
.rate-options p { font-size: .81rem; color: var(--muted); line-height: 1.6; margin: 5px 0 6px; }
.rate-options .rate-error { color: var(--danger); }
</style>
