<script setup lang="ts">
import { computed, onMounted, ref, useId } from 'vue'
import { validTargetURL, type Endpoint, type EndpointChanges } from './endpoints'

const props = defineProps<{ initial?: Endpoint; busy: boolean }>()
const emit = defineEmits<{ save: [changes: EndpointChanges]; cancel: [] }>()
const id = useId()
const field = ref<HTMLInputElement>()
const name = ref(props.initial?.name ?? '')
const target = ref(props.initial?.target_url ?? '')
const description = ref(props.initial?.description ?? '')
const normalizedName = computed(() => name.value.replace(/^\p{White_Space}+|\p{White_Space}+$/gu, ''))
const nameLength = computed(() => Array.from(normalizedName.value).length)
const validURL = computed(() => validTargetURL(target.value))
const descriptionLength = computed(() => Array.from(description.value).length)
const changes = computed<EndpointChanges>(() => {
  const data: EndpointChanges = {}
  if (normalizedName.value !== props.initial?.name) data.name = normalizedName.value
  if (target.value !== props.initial?.target_url) data.target_url = target.value
  if (description.value !== (props.initial?.description ?? '')) data.description = description.value
  return data
})
const valid = computed(() => nameLength.value > 0 && nameLength.value <= 100 && validURL.value &&
  descriptionLength.value <= 500 && Object.keys(changes.value).length > 0)
onMounted(() => field.value?.focus())

function submit() {
  if (!props.busy && valid.value) emit('save', changes.value)
}
</script>

<template>
  <form class="endpoint-form" @submit.prevent="submit">
    <label :for="id + '-name'">端点名称</label>
    <input :id="id + '-name'" ref="field" v-model="name" required :disabled="busy" autocomplete="off">
    <small v-if="nameLength > 100" class="message error">端点名称最多 100 个字符。</small>
    <label :for="id + '-url'">目标 URL</label>
    <input :id="id + '-url'" v-model="target" type="url" required :disabled="busy" placeholder="https://example.com/webhook" autocomplete="off">
    <small v-if="target && !validURL" class="message error">请填写有效的 HTTP 或 HTTPS 地址，最多 2048 个字符，请移除用户信息和片段标识。</small>
    <label :for="id + '-description'">描述</label>
    <textarea :id="id + '-description'" v-model="description" rows="3" :disabled="busy"></textarea>
    <small v-if="descriptionLength > 500" class="message error">描述最多 500 个字符。</small>
    <p v-if="!initial" class="detail">创建后会显示一次签名密钥，请及时保存到接收服务。</p>
    <div class="endpoint-actions">
      <button type="button" class="secondary" :disabled="busy" @click="emit('cancel')">取消</button>
      <button class="action" :disabled="busy || !valid">{{ initial ? '保存修改' : '保存端点' }}</button>
    </div>
  </form>
</template>
