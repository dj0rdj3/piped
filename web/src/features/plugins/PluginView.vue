<script setup lang="ts">
import type { PropType } from 'vue';
import type {
  PluginPackage,
  PluginView,
  PluginField,
  PluginComponent,
  PluginInput,
  PluginPreview,
} from '../../lib/contracts.d.ts';
import { computed, onBeforeUnmount, onMounted, reactive, ref } from 'vue';
import { TriangleAlert } from '@lucide/vue';
import AppButton from '../../components/ui/AppButton.vue';
import FormInput from '../../components/ui/FormInput.vue';
import StatusMessage from '../../components/ui/StatusMessage.vue';
import PluginFrame from './PluginFrame.vue';
import PluginActionStatus from './PluginActionStatus.vue';
import { api } from '../../lib/api.ts';
import { syncConfigurations } from './sync-configurations.ts';
import { registerUnsavedChanges } from '../../lib/unsaved-changes.ts';

const props = defineProps({
  plugin: { type: Object as PropType<PluginPackage>, required: true },
  view: { type: Object as PropType<PluginView>, required: true },
  connectionDirty: { type: Boolean, default: false },
  saveConnection: { type: Function as PropType<() => Promise<boolean>>, default: null },
  previewAction: { type: Function as PropType<PluginPreview>, default: null },
});
const emit = defineEmits(['signed-out']);
const inputs = reactive(Object.create(null));
const output = ref(Object.create(null));
const error = ref('');
const busy = ref(false);
const statusRefresh = ref(0);
const permissionReviews = reactive<Record<string, boolean>>(Object.create(null));
const baseline = Object.create(null);
const statusComponents = computed(() =>
  props.view.components.filter((component) => component.type === 'action-status'),
);
const contentComponents = computed(() =>
  props.view.components.filter(
    (component) =>
      component.type !== 'action-status' &&
      (component.type !== 'text' || !component.data || display(output.value[component.data])),
  ),
);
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

async function runAction(action: string, input: PluginInput, signal: AbortSignal, preview = false) {
  let result;
  if (preview) {
    if (!props.previewAction) {
      throw new Error('Connection settings are not ready.');
    }
    result = await props.previewAction(action, input, signal);
  } else if (action === props.plugin.manifest.configuration_sync) {
    result = await syncConfigurations(props.plugin, action, input, signal);
  } else {
    result = await api(
      `/plugins/${props.plugin.configuration_id || props.plugin.manifest.id}/actions/${action}`,
      {
        method: 'POST',
        body: { input },
        signal,
      },
    );
  }
  if (result.error) {
    throw new Error(result.error);
  }
  if (mounted && !signal.aborted) {
    output.value = { ...output.value, ...result.data };
    for (const component of props.view.components) {
      const values = component.type === 'form' && component.data && result.data[component.data];
      if (!values || typeof values !== 'object' || Array.isArray(values)) {
        continue;
      }
      for (const field of component.fields!) {
        if (['string', 'number', 'boolean'].includes(typeof values[field.id])) {
          const key = `${component.id}:${field.id}`;
          inputs[key] =
            field.type === 'checkbox' ? values[field.id] === true : String(values[field.id]);
          if (!preview) {
            baseline[key] = inputs[key];
          }
        }
      }
    }
  }
  return result.data;
}

async function execute<T>(operation: () => Promise<T>, signal = controller.signal) {
  if (busy.value) {
    throw new Error('Plugin execution is busy.');
  }
  busy.value = true;
  error.value = '';
  try {
    return await operation();
  } catch (caught) {
    const err = caught as import('../../lib/contracts.d.ts').ErrorDetails;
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
      statusRefresh.value++;
    }
  }
}

async function invoke(action: string, input: PluginInput, signal = controller.signal) {
  return execute(() => runAction(action, input, signal), signal);
}

onMounted(async () => {
  if (props.view.load) {
    try {
      await invoke(props.view.load, {});
    } catch {
      // invoke reports load and authorization failures.
    }
  }
});

function options(field: PluginField) {
  const value = output.value?.[field.options!];
  return Array.isArray(value) ? value.slice(0, 1000) : [];
}

function formDirty(component: PluginComponent) {
  return (
    permissionsNeedReview(component) ||
    (component.save_connection && props.connectionDirty) ||
    (component.fields || []).some(
      (field) => inputs[`${component.id}:${field.id}`] !== baseline[`${component.id}:${field.id}`],
    )
  );
}

function permissionsNeedReview(component: PluginComponent) {
  return !!permissionReviews[component.after_action || component.action || ''];
}

async function submit(component: PluginComponent, preview = false) {
  if (
    !preview &&
    permissionsNeedReview(component) &&
    !window.confirm(
      `Approve ${props.plugin.manifest.name} ${props.plugin.manifest.version} for its saved schedule and notifications, then ${component.label.toLowerCase()}?\n\nArchive: ${props.plugin.sha256}\nCapabilities: ${props.plugin.manifest.capabilities.join(', ') || 'none'}`,
    )
  ) {
    return;
  }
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
    await execute(async () => {
      if (preview) {
        await runAction(component.preview_action!, input, controller.signal, true);
        return;
      }
      if (!component.clean_label || formDirty(component)) {
        if (
          component.save_connection &&
          (!props.saveConnection || !(await props.saveConnection()))
        ) {
          throw new Error('Connection settings could not be saved.');
        }
        if (!mounted || controller.signal.aborted) {
          return;
        }
        await runAction(component.action!, input, controller.signal);
        if (!mounted || controller.signal.aborted) {
          return;
        }
        for (const field of component.fields || []) {
          const key = `${component.id}:${field.id}`;
          baseline[key] = inputs[key];
        }
      }
      if (component.after_action) {
        await runAction(component.after_action, {}, controller.signal);
      }
    });
  } catch {
    // execute supplies the visible error and authentication handling.
  }
}

function fieldSections(component: PluginComponent) {
  const sections: { label: string; fields: PluginField[] }[] = [];
  for (const field of component.fields || []) {
    const label = field.section || '';
    if (!sections.length || sections.at(-1)!.label !== label) {
      sections.push({ label, fields: [] });
    }
    sections.at(-1)!.fields.push(field);
  }
  return sections;
}

function display(value: unknown) {
  return typeof value === 'string' || typeof value === 'number' || typeof value === 'boolean'
    ? String(value)
    : '';
}

function rows(component: PluginComponent) {
  const value = output.value?.[component.data!];
  return Array.isArray(value) ? value.slice(0, 1000) : [];
}
</script>

<template>
  <div class="space-y-4">
    <StatusMessage
      v-if="error"
      variant="error"
      class="mx-auto w-full max-w-xl"
    >
      {{ error }}
    </StatusMessage>
    <StatusMessage
      v-if="Object.values(permissionReviews).some(Boolean)"
      class="mx-auto w-full max-w-xl"
    >
      This plugin archive changed. Review its capabilities before renewing the saved schedule and
      notifications.
    </StatusMessage>
    <section
      v-for="component in statusComponents"
      :key="component.id"
      :aria-label="component.label"
      class="mx-auto w-full max-w-xl min-w-0"
    >
      <PluginActionStatus
        :plugin-id="plugin.configuration_id || plugin.manifest.id"
        :action="component.action!"
        :label="component.label"
        :refresh="statusRefresh"
        @review-required="permissionReviews[component.action!] = $event"
        @signed-out="emit('signed-out')"
      />
    </section>
    <slot name="connection" />
    <section
      v-for="component in contentComponents"
      :key="component.id"
      :aria-label="component.label"
      class="min-w-0"
      :class="component.type === 'table' ? 'w-full' : 'mx-auto w-full max-w-xl'"
    >
      <template v-if="component.type === 'text'">
        <h3
          v-if="!component.data"
          class="mb-2 text-sm font-medium"
        >
          {{ component.label }}
        </h3>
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
                :class="
                  column.warning_emphasis && display(row?.[column.warning!])
                    ? 'font-semibold text-error'
                    : ''
                "
              >
                {{ display(row?.[column.key]) }}
                <span
                  v-if="column.warning && display(row?.[column.warning!])"
                  class="ml-2 inline-flex align-middle"
                  :class="column.warning_emphasis ? 'text-error' : 'text-warning'"
                  role="img"
                  :title="display(row?.[column.warning!])"
                  :aria-label="display(row?.[column.warning!])"
                >
                  <TriangleAlert
                    :size="column.warning_emphasis ? 20 : 15"
                    aria-hidden="true"
                  />
                </span>
              </td>
            </tr>
            <tr v-if="!rows(component).length">
              <td
                :colspan="component.columns!.length"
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
        <fieldset
          v-for="(section, sectionIndex) in fieldSections(component)"
          :key="sectionIndex"
          :aria-label="section.label || undefined"
          class="min-w-0 space-y-4 border-0 p-0"
        >
          <legend
            v-if="section.label"
            class="mb-4 flex w-full items-center gap-3 px-0 text-sm font-[550] after:h-px after:flex-1 after:bg-border"
          >
            {{ section.label }}
          </legend>
          <div
            v-for="field in section.fields"
            :key="field.id"
          >
            <label
              v-if="field.type === 'checkbox'"
              :for="`${view.id}-${component.id}-${field.id}`"
              class="flex items-center gap-2 text-sm font-medium"
            >
              <input
                :id="`${view.id}-${component.id}-${field.id}`"
                v-model="inputs[`${component.id}:${field.id}`]"
                type="checkbox"
                :required="field.required"
                :disabled="busy"
                class="size-4 accent-accent"
              />
              {{ field.label }}
            </label>
            <template v-else>
              <label
                :for="`${view.id}-${component.id}-${field.id}`"
                class="mb-2 block text-sm font-medium"
              >
                {{ field.label }}
              </label>
              <select
                v-if="field.type === 'select'"
                :id="`${view.id}-${component.id}-${field.id}`"
                v-model="inputs[`${component.id}:${field.id}`]"
                :required="field.required"
                :disabled="busy"
                class="h-[3.125rem] w-full rounded-lg border border-border-strong bg-surface px-3.5 py-3 text-foreground focus:border-focus focus:outline-none focus:ring-3 focus:ring-focus-ring"
              >
                <option
                  value=""
                  disabled
                >
                  Select an option
                </option>
                <option
                  v-for="(option, index) in options(field)"
                  :key="index"
                  :value="display(option?.value)"
                >
                  {{ display(option?.label) }}
                </option>
              </select>
              <FormInput
                v-else
                :id="`${view.id}-${component.id}-${field.id}`"
                v-model="inputs[`${component.id}:${field.id}`]"
                class="h-[3.125rem]"
                :type="field.type"
                :required="field.required"
                :disabled="busy"
                maxlength="4096"
                autocomplete="off"
              />
            </template>
          </div>
        </fieldset>
        <div class="flex flex-wrap gap-2">
          <AppButton
            v-if="component.preview_action"
            type="button"
            variant="secondary"
            :disabled="busy"
            @click="submit(component, true)"
          >
            {{
              component.save_connection && connectionDirty
                ? component.connection_preview_label || 'Preview'
                : 'Preview'
            }}
          </AppButton>
          <AppButton
            type="submit"
            variant="primary"
            :disabled="busy"
          >
            {{
              permissionsNeedReview(component)
                ? `Review and ${component.clean_label?.toLowerCase() || 'save'}`
                : component.clean_label && !formDirty(component)
                  ? component.clean_label
                  : component.label
            }}
          </AppButton>
        </div>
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
