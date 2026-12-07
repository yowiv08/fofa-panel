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
      <div class="job-progress-title">
        <JobStatus :status="job.status" />
        <strong>{{ kindNames[job.kind] }}</strong>
      </div>
      <el-button
        v-if="cancellable && !terminal(job)"
        class="job-progress-cancel"
        size="small"
        @click="$emit('cancel')"
        >取消任务</el-button
      >
    </div>
    <p
      v-if="job.message && job.message !== job.error?.message"
      class="job-progress-message"
    >
      {{ job.message }}
    </p>
    <div
      v-if="!terminal(job)"
      class="task-indeterminate"
      aria-label="任务正在执行"
    >
      <span />
    </div>
    <el-alert
      v-if="job.error"
      class="job-progress-error"
      :title="job.error.message"
      :description="`错误代码：${job.error.code}`"
      :closable="false"
      type="error"
      show-icon
    />
    <div class="job-progress-footer">
      <div class="job-progress-meta">
        <span class="job-progress-time">{{ dateText(job.created_at) }}</span>
        <code class="mono job-progress-id">{{ job.id }}</code>
      </div>
      <router-link :to="{ path: '/tasks', query: { job: job.id } }"
        >任务详情 →</router-link
      >
    </div>
  </div>
</template>
