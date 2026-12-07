<script setup lang="ts">
import { pretty, copyText } from "@/utils/panel";
defineProps<{ value: unknown; label?: string }>();
</script>
<template>
  <div class="value-viewer">
    <div class="value-viewer-bar">
      <span>{{ label }}</span
      ><el-button text size="small" @click="copyText(pretty(value))"
        >复制</el-button
      >
    </div>
    <pre>{{ pretty(value) || "—" }}</pre>
  </div>
</template>
