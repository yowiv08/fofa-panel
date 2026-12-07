<script setup lang="ts">
defineProps<{ title: string; description?: string }>();
</script>
<template>
  <section class="panel-page">
    <header class="panel-page-header">
      <div>
        <h1>{{ title }}</h1>
        <p v-if="description">{{ description }}</p>
      </div>
      <div class="panel-page-actions"><slot name="actions" /></div>
    </header>
    <slot />
  </section>
</template>
