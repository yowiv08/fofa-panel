<script setup lang="ts">
import type { Job } from "@/api/panel";
import { dateText, kindNames, terminal } from "@/utils/panel";
import JobStatus from "./JobStatus.vue";
defineProps<{ job: Job; cancellable?: boolean }>();
defineEmits<{ cancel: [] }>();
</script>
<template>
  <div class="job-progress" :data-job-id="job.id" :data-job-status="job.status">
    <div class="job-progress-heading">
      <div class="inline-items">
        <JobStatus :status="job.status" /><strong>{{
          kindNames[job.kind]
        }}</strong
        ><span>{{ job.message }}</span>
      </div>
      <el-button
        v-if="cancellable && !terminal(job)"
        size="small"
        @click="$emit('cancel')"
        >取消任务</el-button
      >
    </div>
    <div
      v-if="!terminal(job)"
      class="task-indeterminate"
      aria-label="任务正在执行"
    >
      <span />
    </div>
    <el-alert
      v-if="job.error"
      class="mt-3"
      :title="job.error.message"
      :description="`错误代码：${job.error.code}`"
      :closable="false"
      type="error"
      show-icon
    />
    <div class="job-progress-footer">
      <span>{{ dateText(job.created_at) }}</span
      ><span class="mono">{{ job.id }}</span
      ><router-link :to="{ path: '/tasks', query: { job: job.id } }"
        >任务详情 →</router-link
      >
    </div>
  </div>
</template>
