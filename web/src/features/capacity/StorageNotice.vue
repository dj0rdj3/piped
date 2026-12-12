<script setup lang="ts">
import { onMounted, onUnmounted, ref } from 'vue';
import { AlertTriangle } from '@lucide/vue';
import { api } from '../../lib/api.ts';
import type { RuntimeStatus } from '../../lib/api-contracts.d.ts';
import type { ErrorDetails } from '../../lib/contracts.d.ts';

const emit = defineEmits(['signed-out']);
const status = ref<RuntimeStatus | null>(null);
let timer: number | undefined;
let request: AbortController | undefined;
let stopped = false;

async function refresh() {
  const controller = new AbortController();
  request = controller;
  try {
    const current = await api('/runtime', { signal: controller.signal });
    if (stopped || request !== controller) {
      return;
    }
    status.value = current;
  } catch (caught) {
    if (stopped || request !== controller) {
      return;
    }
    if ((caught as ErrorDetails).status === 401) {
      emit('signed-out');
      return;
    }
  }
  timer = window.setTimeout(refresh, 30000);
}

onMounted(refresh);
onUnmounted(() => {
  stopped = true;
  window.clearTimeout(timer);
  request?.abort();
});
</script>

<template>
  <div
    v-if="status?.capacity_limited"
    role="status"
    class="mb-2 flex gap-2 rounded-lg border border-amber-500/30 bg-amber-500/10 p-3 text-xs leading-5 text-amber-800 dark:text-amber-200"
  >
    <AlertTriangle
      :size="16"
      class="mt-0.5 shrink-0"
      aria-hidden="true"
    />
    <p>
      <template v-if="status.capacity_known">
        Storage low: {{ status.available_disk_mib }} MiB free; {{ status.minimum_disk_mib }} MiB
        reserved.
      </template>
      <template v-else>Storage capacity is unavailable.</template>
      New runs are paused.
    </p>
  </div>
</template>
