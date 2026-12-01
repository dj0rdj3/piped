<script setup>
import { computed, onBeforeUnmount, onMounted, ref } from 'vue';
import { RefreshCw, Search } from '@lucide/vue';
import AppButton from '../../components/ui/AppButton.vue';
import PageHeading from '../../components/ui/PageHeading.vue';
import StatusMessage from '../../components/ui/StatusMessage.vue';
import PluginView from './PluginView.vue';
import PluginSecretsDialog from './PluginSecretsDialog.vue';
import { api } from '../../lib/api.js';
import { confirmDiscardChanges } from '../../lib/unsaved-changes.js';

const emit = defineEmits(['open-navigation', 'signed-out']);
const plugins = ref([]);
const query = ref('');
const loading = ref(false);
const error = ref('');
const selected = ref(null);
const viewID = ref('');
const secretsTarget = ref(null);
let request;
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
  } catch (err) {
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

function open(plugin) {
  if (!confirmDiscardChanges(window)) {
    return;
  }
  selected.value = plugin;
  viewID.value = plugin?.manifest.views[0]?.id || '';
}

function selectView(id) {
  if (confirmDiscardChanges(window)) {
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
    <PageHeading
      :title="selected ? selected.manifest.name : 'Plugins'"
      title-id="plugins-title"
      @open-navigation="emit('open-navigation')"
    >
      <AppButton
        v-if="selected"
        variant="secondary"
        @click="open(null)"
      >
        Back to plugins
      </AppButton>
    </PageHeading>
    <StatusMessage
      v-if="error"
      variant="error"
    >
      {{ error }}
    </StatusMessage>
    <template v-if="selected">
      <div
        v-if="selected.manifest.views.length > 1"
        class="mb-5 flex flex-wrap gap-2"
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
        v-if="view"
        :key="`${selected.sha256}-${viewID}`"
        :plugin="selected"
        :view="view"
        @signed-out="emit('signed-out')"
      />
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
                  class="mr-2"
                  :disabled="!plugin.enabled"
                  @click="secretsTarget = plugin"
                >
                  Secrets
                </AppButton>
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
    <PluginSecretsDialog
      v-if="secretsTarget"
      :key="secretsTarget.sha256"
      :plugin="secretsTarget"
      @close="secretsTarget = null"
      @saved="secretsTarget = null"
      @signed-out="emit('signed-out')"
    />
  </main>
</template>
