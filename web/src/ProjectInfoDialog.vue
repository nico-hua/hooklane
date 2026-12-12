<script setup lang="ts">
import CopyValue from './CopyValue.vue'
import FormDialog from './FormDialog.vue'
import { localTime } from './display'
import type { Project } from './projectRoutes'

defineProps<{ project: Project; organisation: string }>()
defineEmits<{ close: [] }>()
</script>

<template>
  <FormDialog title="项目信息" class="project-info-dialog" :busy="false" @cancel="$emit('close')">
    <dl class="endpoint-metadata">
      <dt>项目名称</dt><dd>{{ project.name }}</dd>
      <dt>项目 ID</dt><dd class="mono"><CopyValue label="项目 ID" :value="project.id" /></dd>
      <dt>所属组织</dt><dd>{{ organisation }}</dd>
      <dt>组织 ID</dt><dd class="mono"><CopyValue label="组织 ID" :value="project.organisation_id" /></dd>
      <dt>创建时间</dt><dd><time :datetime="project.created_at">{{ localTime(project.created_at) }}</time></dd>
      <dt>更新时间</dt><dd><time :datetime="project.updated_at">{{ localTime(project.updated_at) }}</time></dd>
    </dl>
    <div class="dialog-actions"><button type="button" class="secondary" autofocus @click="$emit('close')">关闭</button></div>
  </FormDialog>
</template>
