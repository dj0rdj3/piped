<script setup>
import { computed, onBeforeUnmount, onMounted, reactive, ref } from 'vue';
import { KeyRound, LoaderCircle } from '@lucide/vue';
import AppButton from '../../components/ui/AppButton.vue';
import AppDialog from '../../components/ui/AppDialog.vue';
import FormInput from '../../components/ui/FormInput.vue';
import StatusMessage from '../../components/ui/StatusMessage.vue';
import { api } from '../../lib/api.js';

const props = defineProps({ plugin: { type: Object, required: true } });
const emit = defineEmits(['close', 'saved', 'signed-out']);
const rows = reactive(
  (props.plugin.manifest.secrets || []).map((name) => ({
    name,
    value: '',
    configured: false,
    remove: false,
  })),
);
const loading = ref(true);
const busy = ref(false);
const error = ref('');
const version = ref(0);
const dialog = ref(null);
const dirty = computed(() => rows.some((row) => row.value || row.remove));
const ready = ref(false);
const controller = new AbortController();
let mounted = true;

onMounted(async () => {
  try {
    const result = await api(`/plugins/${props.plugin.manifest.id}/secrets`, {
      signal: controller.signal,
    });
    if (!mounted) {
      return;
    }
    version.value = result.version;
    ready.value = true;
    for (const name of result.secret_names) {
      const row = rows.find((item) => item.name === name);
      if (row) {
        row.configured = true;
      } else {
        rows.push({ name, value: '', configured: true, remove: false, retired: true });
      }
    }
  } catch (err) {
    if (mounted) {
      error.value = err.message;
      if (err.status === 401) {
        emit('signed-out');
      }
    }
  } finally {
    if (mounted) {
      loading.value = false;
    }
  }
});

onBeforeUnmount(() => {
  mounted = false;
  controller.abort();
  for (const row of rows) {
    row.value = '';
  }
});

async function submit() {
  if (busy.value || !ready.value) {
    return;
  }
  busy.value = true;
  error.value = '';
  try {
    await api(`/plugins/${props.plugin.manifest.id}/secrets`, {
      method: 'PUT',
      signal: controller.signal,
      body: {
        version: version.value,
        secrets: rows
          .filter((row) => row.remove || row.value)
          .map((row) => ({
            name: row.name,
            ...(row.remove ? { remove: true } : { value: row.value }),
          })),
      },
    });
    if (mounted) {
      emit('saved');
    }
  } catch (err) {
    if (mounted) {
      error.value = err.message;
      if (err.status === 401) {
        emit('signed-out');
      }
    }
  } finally {
    for (const row of rows) {
      row.value = '';
    }
    busy.value = false;
  }
}
</script>

<template>
  <AppDialog
    ref="dialog"
    title="Plugin secrets"
    title-id="plugin-secrets-title"
    :dirty="dirty"
    :busy="busy"
    @close="emit('close')"
  >
    <template #icon><KeyRound :size="21" /></template>
    <p class="text-sm text-muted">
      {{ plugin.manifest.name }} can read these secrets in its backend.
    </p>
    <form @submit.prevent="submit">
      <p
        v-if="loading"
        class="my-4 text-sm text-muted"
      >
        Loading&hellip;
      </p>
      <p
        v-if="!loading && !rows.length"
        class="my-4 text-sm text-muted"
      >
        No declared or saved secrets.
      </p>
      <fieldset
        :disabled="busy || !ready"
        class="min-w-0 border-0 p-0"
      >
        <div
          v-for="row in rows"
          :key="row.name"
          class="my-4"
        >
          <label
            :for="`plugin-secret-${row.name}`"
            class="mb-2 block text-sm font-[550]"
          >
            {{ row.name }}
          </label>
          <FormInput
            v-if="!row.retired"
            :id="`plugin-secret-${row.name}`"
            v-model="row.value"
            type="password"
            autocomplete="new-password"
            maxlength="4096"
            :disabled="row.remove"
            :placeholder="row.configured ? 'Leave empty to keep' : 'Not configured'"
          />
          <label
            v-if="row.configured"
            class="mt-2 flex items-center gap-2 text-xs text-muted"
          >
            <input
              v-model="row.remove"
              type="checkbox"
            />
            {{
              row.retired
                ? 'Remove secret no longer declared by this package'
                : 'Remove saved value'
            }}
          </label>
        </div>
      </fieldset>
      <StatusMessage
        v-if="error"
        variant="error"
      >
        {{ error }}
      </StatusMessage>
      <div class="mt-6 flex justify-end gap-2">
        <AppButton
          variant="secondary"
          :disabled="busy"
          @click="dialog.requestClose()"
        >
          Cancel
        </AppButton>
        <AppButton
          type="submit"
          :disabled="busy || !ready"
        >
          <LoaderCircle
            v-if="busy"
            :size="17"
            class="animate-spin"
          />
          Save secrets
        </AppButton>
      </div>
    </form>
  </AppDialog>
</template>
