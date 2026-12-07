<script setup lang="ts">
import { useRouter } from "vue-router";
import { useTaskStore } from "@/store/modules/tasks";
import TaskIcon from "~icons/ri/task-line";
const tasks = useTaskStore();
const router = useRouter();
</script>
<template>
  <button
    class="fofa-task-shortcut navbar-bg-hover"
    title="查看后台任务"
    aria-label="查看后台任务"
    @click="router.push('/tasks')"
  >
    <el-badge :value="tasks.active.length" :hidden="tasks.active.length === 0"
      ><IconifyIconOffline :icon="TaskIcon"
    /></el-badge>
  </button>
</template>
<style scoped>
.fofa-task-shortcut {
  height: 48px;
  padding: 0 16px;
  display: flex;
  align-items: center;
  cursor: pointer;
  font-size: 19px;
  border: 0;
  color: inherit;
  background: transparent;
}
.fofa-task-shortcut:focus-visible {
  outline: 2px solid var(--el-color-primary);
  outline-offset: -3px;
}
</style>
