<script setup lang="ts">
import type { PropType } from 'vue';
import type { PluginPackage, PluginSecrets, JSONValue } from '../../lib/contracts.d.ts';
import { computed, nextTick, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue';
import { LoaderCircle, RefreshCw } from '@lucide/vue';
import AppButton from '../../components/ui/AppButton.vue';
import FormInput from '../../components/ui/FormInput.vue';
import StatusMessage from '../../components/ui/StatusMessage.vue';
import { api } from '../../lib/api.ts';
import { registerUnsavedChanges } from '../../lib/unsaved-changes.ts';

const props = defineProps({
  plugin: { type: Object as PropType<PluginPackage>, required: true },
  saveWithAction: { type: Boolean, default: false },
  autofocus: { type: Boolean, default: false },
});
const emit = defineEmits(['saved', 'signed-out', 'dirty-change']);
const rows = reactive<import('../../lib/contracts.d.ts').PluginSecretRow[]>(
  (props.plugin.manifest.secrets || []).map((name) => ({
    name,
    value: '',
    configured: false,
    retired: false,
    remove: false,
  })),
);
const certificates = reactive(
  (props.plugin.manifest.connections || [])
    .filter((connection) => connection.insecure_skip_verify)
    .map((connection) => ({ id: connection.id, verify: true, saved: true })),
);
const loading = ref(true);
const form = ref<HTMLFormElement | null>(null);
const busy = ref(false);
const error = ref('');
const version = ref(0);
const message = ref('');
const testing = ref(false);
const connectionNames = new Set(
  (props.plugin.manifest.connections || []).flatMap((connection) =>
    [
      connection.origin_secret,
      connection.authorization_username_secret,
      connection.authorization_secret,
    ].filter(Boolean),
  ),
);
const dirty = computed(
  () =>
    rows.some((row) => row.value || row.remove) ||
    certificates.some((row) => row.verify !== row.saved),
);
const ready = ref(false);
const controller = new AbortController();
let mounted = true;
let autofocusPending = props.autofocus;
const stopGuard = registerUnsavedChanges(() => dirty.value, window);
watch(dirty, (value) => {
  if (props.saveWithAction) {
    emit('dirty-change', value);
  }
});

function applyMetadata(result: PluginSecrets) {
  version.value = result.version;
  for (const row of certificates) {
    row.verify = result.verify_certificates?.[row.id] !== false;
    row.saved = row.verify;
  }
  const declared = props.plugin.manifest.secrets || [];
  const names = [...new Set([...declared, ...result.secret_names])];
  rows.splice(
    0,
    rows.length,
    ...names.map((name) => ({
      name,
      value: '',
      configured: result.secret_names.includes(name),
      remove: false,
      retired: !declared.includes(name),
    })),
  );
  ready.value = true;
}

async function load() {
  loading.value = true;
  ready.value = false;
  for (const row of rows) {
    row.value = '';
    row.remove = false;
  }
  error.value = '';
  message.value = '';
  try {
    const result = await api(
      `/plugins/${props.plugin.configuration_id || props.plugin.manifest.id}/secrets`,
      {
        signal: controller.signal,
      },
    );
    if (!mounted) {
      return;
    }
    applyMetadata(result);
  } catch (caught) {
    const err = caught as import('../../lib/contracts.d.ts').ErrorDetails;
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
  if (mounted && ready.value && autofocusPending) {
    autofocusPending = false;
    await nextTick();
    if (mounted) {
      form.value?.querySelector<HTMLInputElement>('input[type="url"]')?.focus();
    }
  }
}

onMounted(load);

function reload() {
  if (
    loading.value ||
    busy.value ||
    (dirty.value && !window.confirm('Discard unsaved connection settings?'))
  ) {
    return;
  }
  load();
}

function fieldType(name: string) {
  if (
    (props.plugin.manifest.connections || []).some(
      (connection) => connection.authorization_username_secret === name,
    )
  ) {
    return 'text';
  }
  return (props.plugin.manifest.connections || []).some(
    (connection) => connection.origin_secret === name,
  )
    ? 'url'
    : 'password';
}

function placeholder(row: import('../../lib/contracts.d.ts').PluginSecretRow) {
  const hints = props.plugin.manifest.secret_placeholders;
  return hints && Object.hasOwn(hints, row.name)
    ? hints[row.name]
    : row.configured
      ? 'Leave empty to keep'
      : 'Not configured';
}

function fieldLabel(name: string) {
  if (
    (props.plugin.manifest.connections || []).some(
      (connection) =>
        connection.authorization_username_secret && connection.authorization_secret === name,
    )
  ) {
    return 'Token';
  }
  return name
    .split('-')
    .map((word) => (word === 'api' ? 'API' : word))
    .join(' ')
    .replace(/^./, (letter) => letter.toUpperCase());
}

onBeforeUnmount(() => {
  mounted = false;
  controller.abort();
  stopGuard();
  for (const row of rows) {
    row.value = '';
  }
});

async function submit() {
  if (busy.value || loading.value || !ready.value) {
    return false;
  }
  if (!dirty.value) {
    return true;
  }
  busy.value = true;
  error.value = '';
  message.value = '';
  try {
    const result = await api(
      `/plugins/${props.plugin.configuration_id || props.plugin.manifest.id}/secrets`,
      {
        method: 'PUT',
        signal: controller.signal,
        body: {
          version: version.value,
          secrets: changes(),
          ...certificateChanges(),
        },
      },
    );
    if (mounted) {
      applyMetadata(result);
      message.value = 'Connection saved.';
      emit('saved');
      return true;
    }
    return false;
  } catch (caught) {
    const err = caught as import('../../lib/contracts.d.ts').ErrorDetails;
    if (mounted) {
      error.value = err.message;
      if (err.status === 401) {
        emit('signed-out');
      }
    }
    return false;
  } finally {
    for (const row of rows) {
      row.value = '';
    }
    busy.value = false;
  }
}

function changes() {
  return rows
    .filter((row) => row.remove || row.value)
    .map((row) => ({
      name: row.name,
      ...(row.remove ? { remove: true } : { value: row.value }),
    }));
}

async function testConnection() {
  if (busy.value || loading.value || !ready.value) {
    return;
  }
  busy.value = true;
  testing.value = true;
  error.value = '';
  message.value = '';
  try {
    await checkConnection(controller.signal);
  } catch (caught) {
    const err = caught as import('../../lib/contracts.d.ts').ErrorDetails;
    if (mounted) {
      error.value = err.message;
      if (err.status === 401) {
        emit('signed-out');
      }
    }
  } finally {
    if (mounted) {
      busy.value = false;
      testing.value = false;
    }
  }
}

function certificateChanges() {
  return certificates.length
    ? { verify_certificates: Object.fromEntries(certificates.map((row) => [row.id, row.verify])) }
    : {};
}

function connectionBody() {
  return {
    version: version.value,
    secrets: changes().filter((change) => connectionNames.has(change.name)),
    ...certificateChanges(),
  };
}

function checkConnection(signal: AbortSignal) {
  return api(
    `/plugins/${props.plugin.configuration_id || props.plugin.manifest.id}/connection-test`,
    {
      method: 'POST',
      signal,
      body: connectionBody(),
    },
  );
}

async function previewAction(
  action: string,
  input: Record<string, JSONValue>,
  signal: AbortSignal,
) {
  if (busy.value || loading.value || !ready.value) {
    throw new Error('Connection settings are not ready.');
  }
  busy.value = true;
  try {
    if (dirty.value && props.plugin.manifest.connection_test) {
      await checkConnection(signal);
    }
    if (!mounted || signal.aborted) {
      throw new Error('Preview cancelled.');
    }
    return await api(
      `/plugins/${props.plugin.configuration_id || props.plugin.manifest.id}/actions/${action}/preview`,
      {
        method: 'POST',
        signal,
        body: { ...connectionBody(), input },
      },
    );
  } finally {
    if (mounted) {
      busy.value = false;
    }
  }
}

defineExpose({ save: submit, preview: previewAction });
</script>

<template>
  <section
    v-if="loading || rows.length || error"
    :aria-label="saveWithAction ? 'Connection settings' : undefined"
    :aria-labelledby="saveWithAction ? undefined : 'plugin-connection-title'"
    class="mx-auto w-full max-w-xl"
  >
    <div class="mb-4 flex items-center justify-between gap-3">
      <h2
        id="plugin-connection-title"
        class="flex min-w-0 flex-1 items-center gap-3 text-sm font-[550] after:h-px after:flex-1 after:bg-border"
      >
        Connection
      </h2>
      <AppButton
        v-if="!saveWithAction"
        variant="icon"
        aria-label="Reload connection settings"
        :disabled="loading || busy"
        @click="reload"
      >
        <RefreshCw :size="17" />
      </AppButton>
    </div>
    <form
      ref="form"
      @submit.prevent="!saveWithAction && submit()"
    >
      <p
        v-if="loading"
        class="my-4 text-sm text-muted"
      >
        Loading&hellip;
      </p>
      <fieldset
        :disabled="busy || !ready || loading"
        class="min-w-0 space-y-4 border-0 p-0"
      >
        <div
          v-for="row in rows"
          :key="row.name"
        >
          <label
            :for="`plugin-secret-${row.name}`"
            class="mb-2 block text-sm font-medium"
          >
            {{ fieldLabel(row.name) }}
          </label>
          <FormInput
            v-if="!row.retired"
            :id="`plugin-secret-${row.name}`"
            v-model="row.value"
            class="h-[3.125rem]"
            :type="fieldType(row.name)"
            :autocomplete="fieldType(row.name) === 'password' ? 'new-password' : 'off'"
            maxlength="4096"
            :disabled="row.remove"
            :placeholder="placeholder(row)"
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
              row.retired ? 'Remove setting no longer used by this package' : 'Remove saved value'
            }}
          </label>
        </div>
        <div
          v-for="certificate in certificates"
          :key="certificate.id"
        >
          <label class="flex items-center gap-2 text-sm">
            <input
              v-model="certificate.verify"
              type="checkbox"
            />
            Verify server certificate
            <span v-if="certificates.length > 1">({{ certificate.id }})</span>
          </label>
          <p
            v-if="!certificate.verify"
            class="mt-2 text-xs text-muted"
          >
            HTTPS is encrypted, but the server's identity is not verified. Use this exception only
            for a trusted endpoint.
          </p>
        </div>
      </fieldset>
      <StatusMessage
        v-if="error"
        variant="error"
        class="mt-4"
      >
        {{ error }}
      </StatusMessage>
      <StatusMessage
        v-if="message && !dirty"
        class="mt-4"
      >
        {{ message }}
      </StatusMessage>
      <div
        v-if="!saveWithAction"
        class="mt-4 flex flex-wrap gap-2"
      >
        <AppButton
          type="submit"
          variant="primary"
          :disabled="busy || loading || !ready || !dirty"
        >
          <LoaderCircle
            v-if="busy && !testing"
            :size="17"
            class="animate-spin"
          />
          Save connection
        </AppButton>
        <AppButton
          v-if="plugin.manifest.connection_test"
          type="button"
          variant="secondary"
          :disabled="busy || loading || !ready"
          @click="testConnection"
        >
          <LoaderCircle
            v-if="testing"
            :size="17"
            class="animate-spin"
          />
          Test connection
        </AppButton>
      </div>
    </form>
  </section>
</template>
