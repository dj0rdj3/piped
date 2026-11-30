<script setup>
import { onBeforeUnmount, reactive, ref } from 'vue';
import AppButton from '../../components/ui/AppButton.vue';
import FormInput from '../../components/ui/FormInput.vue';
import StatusMessage from '../../components/ui/StatusMessage.vue';
import PluginFrame from './PluginFrame.vue';
import { api } from '../../lib/api.js';
import { registerUnsavedChanges } from '../../lib/unsaved-changes.js';

const props = defineProps({
  plugin: { type: Object, required: true },
  view: { type: Object, required: true },
});
const emit = defineEmits(['signed-out']);
const inputs = reactive(Object.create(null));
const output = ref(Object.create(null));
const error = ref('');
const busy = ref(false);
const baseline = Object.create(null);
const controller = new AbortController();
let mounted = true;
const stopGuard = registerUnsavedChanges(
  () => Object.keys(inputs).some((key) => inputs[key] !== baseline[key]),
  window,
);

onBeforeUnmount(() => {
  mounted = false;
  controller.abort();
  stopGuard();
});

async function invoke(action, input, signal = controller.signal) {
  if (busy.value) {
    throw new Error('Plugin execution is busy.');
  }
  busy.value = true;
  error.value = '';
  try {
    const result = await api(`/plugins/${props.plugin.manifest.id}/actions/${action}`, {
      method: 'POST',
      body: { input },
      signal,
    });
    if (result.error) {
      throw new Error(result.error);
    }
    if (mounted && !signal.aborted) {
      output.value = result.data;
    }
    return result.data;
  } catch (err) {
    if (mounted && !signal.aborted) {
      error.value = err.message;
      if (err.status === 401) {
        emit('signed-out');
      }
    }
    throw err;
  } finally {
    if (mounted) {
      busy.value = false;
    }
  }
}

async function submit(component) {
  const input = Object.create(null);
  for (const field of component.fields || []) {
    const value = inputs[`${component.id}:${field.id}`];
    input[field.id] =
      field.type === 'checkbox'
        ? !!value
        : field.type === 'number' && value !== '' && value !== undefined
          ? Number(value)
          : value || '';
  }
  try {
    await invoke(component.action, input);
    for (const field of component.fields || []) {
      const key = `${component.id}:${field.id}`;
      baseline[key] = inputs[key];
    }
  } catch {
    // invoke supplies the visible error and authentication handling.
  }
}

function display(value) {
  return typeof value === 'string' || typeof value === 'number' || typeof value === 'boolean'
    ? String(value)
    : '';
}

function rows(component) {
  const value = output.value?.[component.data];
  return Array.isArray(value) ? value.slice(0, 1000) : [];
}
</script>

<template>
  <div class="space-y-5">
    <StatusMessage
      v-if="error"
      variant="error"
    >
      {{ error }}
    </StatusMessage>
    <section
      v-for="component in view.components"
      :key="component.id"
      :aria-label="component.label"
      class="min-w-0"
    >
      <template v-if="component.type === 'text'">
        <h3 class="mb-2 text-sm font-medium">{{ component.label }}</h3>
        <p class="whitespace-pre-wrap text-sm text-muted [overflow-wrap:anywhere]">
          {{ component.data ? display(output[component.data]) : component.text }}
        </p>
      </template>
      <div
        v-else-if="component.type === 'table'"
        class="overflow-x-auto rounded-[.65rem] border border-border bg-surface"
      >
        <table class="w-full border-collapse text-left text-sm">
          <caption class="sr-only">
            {{ component.label }}
          </caption>
          <thead>
            <tr>
              <th
                v-for="column in component.columns"
                :key="column.key"
                scope="col"
                class="border-b border-border bg-surface-muted px-4 py-2.5 font-medium text-muted"
              >
                {{ column.label }}
              </th>
            </tr>
          </thead>
          <tbody>
            <tr
              v-for="(row, index) in rows(component)"
              :key="index"
              class="h-16 border-b border-border last:border-b-0 hover:bg-surface-hover"
            >
              <td
                v-for="column in component.columns"
                :key="column.key"
                class="max-w-80 px-4 py-2.5 [overflow-wrap:anywhere]"
              >
                {{ display(row?.[column.key]) }}
              </td>
            </tr>
            <tr v-if="!rows(component).length">
              <td
                :colspan="component.columns.length"
                class="p-12 text-center text-muted"
              >
                No results.
              </td>
            </tr>
          </tbody>
        </table>
      </div>
      <form
        v-else-if="component.type === 'form'"
        class="max-w-xl space-y-4"
        @submit.prevent="submit(component)"
      >
        <div
          v-for="field in component.fields"
          :key="field.id"
        >
          <label
            :for="`${view.id}-${component.id}-${field.id}`"
            class="mb-2 block text-sm font-medium"
          >
            {{ field.label }}
          </label>
          <input
            v-if="field.type === 'checkbox'"
            :id="`${view.id}-${component.id}-${field.id}`"
            v-model="inputs[`${component.id}:${field.id}`]"
            type="checkbox"
            :required="field.required"
            :disabled="busy"
            class="size-4 accent-accent"
          />
          <FormInput
            v-else
            :id="`${view.id}-${component.id}-${field.id}`"
            v-model="inputs[`${component.id}:${field.id}`]"
            :type="field.type"
            :required="field.required"
            :disabled="busy"
            maxlength="4096"
            autocomplete="off"
          />
        </div>
        <AppButton
          type="submit"
          variant="primary"
          :disabled="busy"
        >
          {{ component.label }}
        </AppButton>
      </form>
      <AppButton
        v-else-if="component.type === 'button'"
        variant="secondary"
        :disabled="busy"
        @click="submit(component)"
      >
        {{ component.label }}
      </AppButton>
      <PluginFrame
        v-else-if="component.type === 'custom'"
        :plugin="plugin"
        :view="view"
        :component="component"
        :invoke="invoke"
      />
    </section>
  </div>
</template>
