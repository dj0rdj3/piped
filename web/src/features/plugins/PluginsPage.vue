<script setup lang="ts">
import type { PluginPackage, JSONValue } from '../../lib/contracts.d.ts';
import { computed, onBeforeUnmount, onMounted, ref } from 'vue';
import { ArrowLeft, RefreshCw, Search } from '@lucide/vue';
import AppButton from '../../components/ui/AppButton.vue';
import PageHeading from '../../components/ui/PageHeading.vue';
import StatusMessage from '../../components/ui/StatusMessage.vue';
import PluginView from './PluginView.vue';
import PluginConnectionForm from './PluginConnectionForm.vue';
import PluginConfigurations from './PluginConfigurations.vue';
import { api } from '../../lib/api.ts';
import { confirmDiscardChanges } from '../../lib/unsaved-changes.ts';

const emit = defineEmits(['open-navigation', 'signed-out']);
const plugins = ref<PluginPackage[]>([]);
const query = ref('');
const loading = ref(false);
const error = ref('');
const selected = ref<PluginPackage | null>(null);
const hasConfiguration = ref(true);
const viewID = ref('');
const connectionForm = ref<import('../../lib/contracts.d.ts').PluginConnectionHandle | null>(null);
const connectionDirty = ref(false);
const focusConnection = ref(false);
let request: AbortController | undefined;
let mounted = true;
const filtered = computed(() => {
  const needle = query.value.toLocaleLowerCase();
  return plugins.value.filter((plugin) =>
    `${plugin.manifest.name} ${plugin.manifest.id}`.toLocaleLowerCase().includes(needle),
  );
});
const view = computed(() =>
  selected.value?.manifest.views.find((item) => item.id === viewID.value),
);
const saveWithAction = computed(
  () => !!view.value?.components.some((component) => component.save_connection),
);

async function saveConnection() {
  return !!(await connectionForm.value?.save());
}

async function previewAction(
  action: string,
  input: Record<string, JSONValue>,
  signal: AbortSignal,
) {
  if (!connectionForm.value) {
    throw new Error('Connection settings are not ready.');
  }
  return connectionForm.value.preview(action, input, signal);
}

async function load() {
  request?.abort();
  const current = new AbortController();
  request = current;
  loading.value = true;
  error.value = '';
  try {
    const result = await api('/plugins', { signal: current.signal });
    if (mounted && request === current && !current.signal.aborted) {
      plugins.value = result.plugins;
    }
  } catch (caught) {
    const err = caught as import('../../lib/contracts.d.ts').ErrorDetails;
    if (mounted && request === current && !current.signal.aborted) {
      error.value = err.message;
      if (err.status === 401) {
        emit('signed-out');
      }
    }
  } finally {
    if (mounted && request === current) {
      loading.value = false;
    }
  }
}

function open(plugin: PluginPackage | null) {
  if (!confirmDiscardChanges(window)) {
    return;
  }
  selected.value = plugin;
  focusConnection.value = false;
  hasConfiguration.value = !plugin?.manifest.configuration_sync;
  connectionDirty.value = false;
  viewID.value = plugin?.manifest.views[0]?.id || '';
}

function selectConfiguration(plugin: PluginPackage | null, { created = false } = {}) {
  focusConnection.value = created;
  hasConfiguration.value = !!plugin;
  connectionDirty.value = false;
  if (!plugin) {
    return;
  }
  selected.value = plugin;
  viewID.value =
    plugin.manifest.views.find((item) => item.id === viewID.value)?.id ||
    plugin.manifest.views[0]?.id ||
    '';
}

function selectView(id: string) {
  if (confirmDiscardChanges(window)) {
    if (id !== viewID.value) {
      connectionDirty.value = false;
      focusConnection.value = false;
    }
    viewID.value = id;
  }
}

onMounted(load);
onBeforeUnmount(() => {
  mounted = false;
  request?.abort();
});
</script>

<template>
  <main class="mx-auto w-full max-w-[86rem] p-6 max-[780px]:p-[1.1rem]">
    <div :class="selected ? 'mx-auto max-w-xl' : ''">
      <AppButton
        v-if="selected"
        variant="secondary"
        class="mb-4"
        @click="open(null)"
      >
        <ArrowLeft :size="17" />
        Back to plugins
      </AppButton>
      <PageHeading
        :title="selected ? selected.manifest.name : 'Plugins'"
        title-id="plugins-title"
        @open-navigation="emit('open-navigation')"
      />
      <StatusMessage
        v-if="error"
        variant="error"
      >
        {{ error }}
      </StatusMessage>
    </div>
    <template v-if="selected">
      <PluginConfigurations
        v-if="selected.manifest.configurations"
        :key="selected.manifest.id"
        :plugin="selected"
        class="mx-auto"
        @select="selectConfiguration"
        @signed-out="emit('signed-out')"
      />
      <div
        v-if="hasConfiguration && selected.manifest.views.length > 1"
        class="mx-auto mb-5 flex max-w-xl flex-wrap gap-2"
        aria-label="Plugin views"
      >
        <AppButton
          v-for="item in selected.manifest.views"
          :key="item.id"
          :variant="item.id === viewID ? 'primary' : 'secondary'"
          :aria-pressed="item.id === viewID"
          @click="selectView(item.id)"
        >
          {{ item.title }}
        </AppButton>
      </div>
      <PluginView
        v-if="view && hasConfiguration"
        :id="selected.manifest.configuration_sync ? 'plugin-server-settings' : undefined"
        :key="`${selected.configuration_id || selected.manifest.id}-${selected.sha256}-${viewID}`"
        :role="selected.manifest.configuration_sync ? 'tabpanel' : undefined"
        :aria-labelledby="
          selected.manifest.configuration_sync
            ? `server-tab-${selected.configuration_id || selected.manifest.id}`
            : undefined
        "
        :plugin="selected"
        :view="view"
        :connection-dirty="connectionDirty"
        :save-connection="saveConnection"
        :preview-action="previewAction"
        @signed-out="emit('signed-out')"
      >
        <template #connection>
          <PluginConnectionForm
            :key="`connection-${selected.configuration_id || selected.manifest.id}-${selected.sha256}-${viewID}`"
            ref="connectionForm"
            :plugin="selected"
            :save-with-action="saveWithAction"
            :autofocus="focusConnection"
            @dirty-change="connectionDirty = $event"
            @signed-out="emit('signed-out')"
          />
        </template>
      </PluginView>
    </template>
    <section
      v-else
      class="overflow-hidden rounded-[.65rem] border border-border bg-surface shadow-sm shadow-black/5 dark:shadow-black/20"
      aria-labelledby="plugins-title"
      :aria-busy="loading"
    >
      <div class="flex flex-wrap items-center justify-between gap-3 px-4 py-3.5">
        <span class="text-sm text-muted">{{ plugins.length }} plugins</span>
        <div class="flex min-w-0 items-center gap-2 max-[560px]:w-full">
          <AppButton
            variant="icon"
            aria-label="Refresh plugins"
            :disabled="loading"
            @click="load"
          >
            <RefreshCw :size="17" />
          </AppButton>
          <div
            class="flex min-w-0 items-center gap-2 rounded-md border border-border-strong px-3 py-2.5 text-muted focus-within:ring-3 focus-within:ring-focus-ring"
          >
            <Search :size="17" />
            <label
              for="search-plugins"
              class="sr-only"
            >
              Search plugins
            </label>
            <input
              id="search-plugins"
              v-model="query"
              type="search"
              placeholder="Search plugins&hellip;"
              class="w-44 min-w-0 bg-transparent text-sm text-foreground outline-none"
            />
          </div>
        </div>
      </div>
      <div class="overflow-x-auto">
        <table class="w-full min-w-[36rem] border-collapse text-left text-sm">
          <thead>
            <tr class="border-y border-border bg-surface-muted text-muted">
              <th
                class="px-4 py-2.5 font-medium"
                scope="col"
              >
                Name
              </th>
              <th
                class="px-4 py-2.5 font-medium"
                scope="col"
              >
                Version
              </th>
              <th
                class="px-4 py-2.5 font-medium"
                scope="col"
              >
                Status
              </th>
              <th
                class="px-4 py-2.5 font-medium"
                scope="col"
              >
                Capabilities
              </th>
              <th
                class="px-4 py-2.5 font-medium"
                scope="col"
              >
                <span class="sr-only">Actions</span>
              </th>
            </tr>
          </thead>
          <tbody>
            <tr
              v-for="plugin in filtered"
              :key="plugin.manifest.id"
              class="h-16 border-b border-border last:border-b-0 hover:bg-surface-hover"
            >
              <td class="px-4 py-2.5">
                <strong class="font-[550]">{{ plugin.manifest.name }}</strong>
                <span class="mt-1 block text-xs text-muted">{{ plugin.manifest.id }}</span>
              </td>
              <td class="px-4 py-2.5">{{ plugin.manifest.version }}</td>
              <td class="px-4 py-2.5 capitalize">{{ plugin.state }}</td>
              <td class="px-4 py-2.5 text-muted">
                {{ plugin.manifest.capabilities.join(', ') || 'None' }}
              </td>
              <td class="px-4 py-2.5 text-right">
                <AppButton
                  variant="secondary"
                  :disabled="!plugin.enabled"
                  @click="open(plugin)"
                >
                  Open
                </AppButton>
              </td>
            </tr>
            <tr v-if="loading && !plugins.length">
              <td
                colspan="5"
                class="p-12 text-center text-muted"
              >
                Loading&hellip;
              </td>
            </tr>
            <tr v-else-if="!error && !filtered.length">
              <td
                colspan="5"
                class="p-12 text-center text-muted"
              >
                {{ query ? 'No matching plugins.' : 'No plugins installed.' }}
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </section>
  </main>
</template>
