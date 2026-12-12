<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref } from 'vue';
import { Download, LoaderCircle } from '@lucide/vue';
import AppButton from '../../components/ui/AppButton.vue';
import AppDialog from '../../components/ui/AppDialog.vue';
import StatusMessage from '../../components/ui/StatusMessage.vue';
import { api } from '../../lib/api.ts';
import { confirmDiscardChanges } from '../../lib/unsaved-changes.ts';

const emit = defineEmits(['signed-out']);
const status = ref<import('../../lib/contracts.d.ts').UpdateStatus | null>(null);
const open = ref(false);
const error = ref('');
const submitting = ref(false);
const following = ref(false);
const waitingSince = ref(0);
const active = computed(() =>
  ['downloading', 'restarting', 'backing_up', 'checking', 'rolling_back'].includes(
    status.value?.phase || '',
  ),
);
const visible = computed(() => status.value?.available.version || following.value);
let timer: number | undefined;
let stopped = false;
let request: AbortController | undefined;

async function refresh() {
  if (stopped) {
    return;
  }
  window.clearTimeout(timer);
  request?.abort();
  const controller = new AbortController();
  request = controller;
  try {
    const result = await api('/update', { signal: controller.signal });
    if (stopped || request !== controller) {
      return;
    }
    status.value = result;
    error.value = '';
    waitingSince.value = 0;
    if (result.phase === 'idle') {
      following.value = false;
    } else if (active.value || ['rolled_back', 'failed'].includes(result.phase)) {
      following.value = true;
    }
  } catch (caught) {
    const err = caught as import('../../lib/contracts.d.ts').ErrorDetails;
    if (stopped || request !== controller) {
      return;
    }
    if (err.status === 401) {
      emit('signed-out');
      return;
    }
    if (following.value) {
      waitingSince.value ||= Date.now();
      error.value =
        Date.now() - waitingSince.value < 120000
          ? 'Waiting for Piped to reconnect...'
          : 'Piped has not reconnected. Check the service logs. This window will keep checking.';
    } else if (open.value) {
      error.value = err.message;
    }
  }
  if (!stopped && request === controller) {
    timer = window.setTimeout(
      refresh,
      active.value || (following.value && status.value?.phase === 'idle') ? 2000 : 1800000,
    );
  }
}

async function start() {
  if (submitting.value || active.value || !confirmDiscardChanges()) {
    return;
  }
  submitting.value = true;
  error.value = '';
  let failure = '';
  try {
    await api('/update', { method: 'POST', body: { version: status.value!.available.version } });
  } catch (caught) {
    const err = caught as import('../../lib/contracts.d.ts').ErrorDetails;
    if (stopped) {
      return;
    }
    if (err.status === 401) {
      emit('signed-out');
      return;
    }
    failure = err.message;
  } finally {
    submitting.value = false;
  }
  if (stopped) {
    return;
  }
  // A lost acknowledgement can still mean the update was accepted.
  following.value = true;
  await refresh();
  if (failure && !following.value) {
    error.value = failure;
  }
}

function reload() {
  if (confirmDiscardChanges()) {
    window.location.reload();
  }
}

onMounted(refresh);
onUnmounted(() => {
  stopped = true;
  window.clearTimeout(timer);
  request?.abort();
});
</script>

<template>
  <AppButton
    v-if="visible"
    class="mb-3 w-full"
    variant="primary"
    @click="open = true"
  >
    <LoaderCircle
      v-if="active"
      :size="17"
      class="motion-safe:animate-spin"
    />
    <Download
      v-else
      :size="17"
    />
    {{ active ? 'Updating Piped' : following ? 'Update status' : 'Update available' }}
  </AppButton>
  <AppDialog
    v-if="open"
    title="Update Piped"
    title-id="update-title"
    @close="open = false"
  >
    <template #icon><Download :size="23" /></template>
    <p class="text-sm leading-relaxed text-muted">
      Installed: {{ status!.current }}
      <span v-if="status!.available.version">
        &middot; Available: {{ status!.available.version }}
      </span>
    </p>
    <p
      v-if="!following"
      class="mt-3 text-sm leading-relaxed text-muted"
    >
      The update includes installed official plugins. It will restart Piped and interrupt running
      jobs. Your configuration and data are kept.
    </p>
    <p
      v-if="!status!.managed || following"
      class="mt-3 text-sm leading-relaxed text-muted"
      role="status"
      aria-live="polite"
    >
      {{ status!.message }}
    </p>
    <StatusMessage
      v-if="error"
      variant="error"
      class="mt-3"
    >
      {{ error }}
    </StatusMessage>
    <div class="mt-5 flex justify-end gap-3">
      <AppButton @click="open = false">Close</AppButton>
      <AppButton
        v-if="status!.phase === 'complete'"
        variant="primary"
        @click="reload"
      >
        Reload Piped
      </AppButton>
      <AppButton
        v-else-if="status!.managed && status!.available.version"
        variant="primary"
        :disabled="submitting || active"
        @click="start"
      >
        {{ submitting || active ? 'Updating...' : 'Update' }}
      </AppButton>
    </div>
  </AppDialog>
</template>
