<script setup lang="ts">
import type { PluginReport } from '../../lib/contracts.d.ts';
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue';
import StatusMessage from '../../components/ui/StatusMessage.vue';
import { api } from '../../lib/api.ts';
import { formatTimestamp } from '../../lib/date-time.ts';

const props = defineProps({
  pluginId: { type: String, required: true },
  action: { type: String, required: true },
  refresh: { type: Number, required: true },
  label: { type: String, default: 'Last sync' },
});
const emit = defineEmits(['signed-out', 'review-required']);
const report = ref<PluginReport | null>(null);
const timestamp = computed(() => {
  const value = report.value?.finished_at || report.value?.started_at;
  return value ? formatTimestamp(value) : '';
});
const outcomeClass = computed(() =>
  report.value?.state === 'succeeded'
    ? 'text-success'
    : report.value?.state === 'failed'
      ? 'text-error'
      : '',
);
const error = ref('');
const controller = new AbortController();
let timer: number | undefined;
let loading = false;
async function load() {
  if (loading || controller.signal.aborted) {
    return;
  }
  loading = true;
  try {
    const value = await api(`/plugins/${props.pluginId}/reports/${props.action}`, {
      signal: controller.signal,
    });
    if (!controller.signal.aborted) {
      report.value = value;
      emit('review-required', value.review_required === true);
      error.value = '';
    }
  } catch (caught) {
    const err = caught as import('../../lib/contracts.d.ts').ErrorDetails;
    if (!controller.signal.aborted) {
      error.value = err.message;
      if (err.status === 401) {
        emit('signed-out');
      }
    }
  } finally {
    loading = false;
  }
}
onMounted(() => {
  load();
  timer = window.setInterval(load, 10000);
});
watch(() => props.refresh, load);
onBeforeUnmount(() => {
  window.clearInterval(timer);
  controller.abort();
});
</script>

<template>
  <StatusMessage
    v-if="error"
    variant="error"
  >
    {{ error }}
  </StatusMessage>
  <dl
    v-if="report"
    class="text-sm text-muted"
    aria-live="polite"
  >
    <div>
      <dt class="inline font-medium">{{ label }}:</dt>
      <dd class="inline">
        <template v-if="timestamp">{{ ` ${timestamp} (` }}</template>
        <template v-else>{{ ' ' }}</template>
        <span :class="outcomeClass">{{ report.state }}</span>
        <template v-if="timestamp">{{ ')' }}</template>
      </dd>
    </div>
  </dl>
  <p
    v-else-if="!error"
    class="text-sm text-muted"
  >
    Loading status...
  </p>
</template>
