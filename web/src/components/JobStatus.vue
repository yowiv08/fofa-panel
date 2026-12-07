<script setup lang="ts">
import type { Job } from "@/api/panel";
import { statusNames, statusColors } from "@/utils/panel";
defineProps<{ status: Job["status"] }>();
</script>
<template>
  <el-tag :type="statusColors[status]" effect="light" round>{{
    statusNames[status]
  }}</el-tag>
</template>
