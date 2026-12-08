<script setup lang="ts">
import type { PropType } from 'vue';
import type { PluginPackage } from '../../lib/contracts.d.ts';
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue';
import { Plus, X } from '@lucide/vue';
import AppButton from '../../components/ui/AppButton.vue';
import FormInput from '../../components/ui/FormInput.vue';
import StatusMessage from '../../components/ui/StatusMessage.vue';
import { api } from '../../lib/api.ts';
import { confirmDiscardChanges } from '../../lib/unsaved-changes.ts';

const props = defineProps({ plugin: { type: Object as PropType<PluginPackage>, required: true } });
const emit = defineEmits(['select', 'signed-out']);
const configurations = ref<PluginPackage[]>([]);
const name = ref('');
const adding = ref(false);
const nameForm = ref<HTMLFormElement | null>(null);
const busy = ref(false);
const ready = ref(false);
const error = ref('');
const controller = new AbortController();
let mounted = true;
let addingTrigger: HTMLElement | null | undefined;
const baseID = props.plugin.manifest.id;
const servers = computed(() => !!props.plugin.manifest.configuration_sync);
const selectedID = computed(() => props.plugin.configuration_id || baseID);
const focusedID = ref(selectedID.value);
watch(selectedID, (id) => {
  focusedID.value = id;
});

onBeforeUnmount(() => {
  mounted = false;
  controller.abort();
});

async function perform(operation: () => Promise<unknown>) {
  if (busy.value) {
    return;
  }
  busy.value = true;
  error.value = '';
  try {
    await operation();
  } catch (caught) {
    const err = caught as import('../../lib/contracts.d.ts').ErrorDetails;
    if (mounted) {
      error.value = servers.value ? err.message.replaceAll('configuration', 'server') : err.message;
      if (err.status === 401) {
        emit('signed-out');
      }
    }
  } finally {
    if (mounted) {
      busy.value = false;
    }
  }
}

onMounted(() =>
  perform(async () => {
    const result = await api(`/plugins/${baseID}/configurations`, { signal: controller.signal });
    if (mounted) {
      configurations.value = result.configurations;
      ready.value = true;
      if (servers.value) {
        const selected =
          configurations.value.find(
            (item) => (item.configuration_id || baseID) === selectedID.value,
          ) ||
          configurations.value[0] ||
          null;
        adding.value = !selected;
        emit('select', selected);
      }
    }
  }),
);

async function toggleAdding(event: MouseEvent) {
  adding.value = !adding.value;
  if (adding.value) {
    addingTrigger = event.currentTarget as HTMLElement;
    await nextTick();
    nameForm.value?.querySelector('input')?.focus();
  }
}

function closeAdding() {
  adding.value = false;
  addingTrigger?.focus();
}

function select(event: Event) {
  const current = props.plugin.configuration_id || baseID;
  if (confirmDiscardChanges(window)) {
    emit(
      'select',
      configurations.value.find(
        (item) => (item.configuration_id || baseID) === (event.target as HTMLSelectElement).value,
      ),
    );
  } else {
    (event.target as HTMLSelectElement).value = current;
  }
}

function selectServer(server: PluginPackage) {
  if ((server.configuration_id || baseID) === selectedID.value) {
    return;
  }
  if (confirmDiscardChanges(window)) {
    emit('select', server);
  }
}

function moveTabFocus(event: KeyboardEvent) {
  if (
    !['ArrowLeft', 'ArrowRight', 'Home', 'End'].includes(event.key) ||
    (event.target as HTMLElement).getAttribute('role') !== 'tab'
  ) {
    return;
  }
  event.preventDefault();
  const tabs = [
    ...(event.currentTarget as HTMLElement).querySelectorAll<HTMLElement>(
      '[role="tab"]:not(:disabled)',
    ),
  ];
  let index = tabs.indexOf(event.target as HTMLElement);
  if (event.key === 'Home') {
    index = 0;
  } else if (event.key === 'End') {
    index = tabs.length - 1;
  } else {
    index = (index + (event.key === 'ArrowRight' ? 1 : -1) + tabs.length) % tabs.length;
  }
  tabs[index].focus();
}

async function create() {
  if (!confirmDiscardChanges(window)) {
    return;
  }
  await perform(async () => {
    const value = await api(`/plugins/${baseID}/configurations`, {
      method: 'POST',
      body: { name: name.value },
      signal: controller.signal,
    });
    if (mounted) {
      configurations.value.push(value);
      name.value = '';
      adding.value = false;
      emit('select', value, { created: true });
    }
  });
}

async function remove(configuration = props.plugin) {
  const id = configuration.configuration_id || baseID;
  const isSelected = id === selectedID.value;
  if (
    (isSelected && !confirmDiscardChanges(window)) ||
    !window.confirm(
      props.plugin.manifest.configuration_sync
        ? `Remove server "${configuration.configuration_name}" and its saved connection? Imported hosts and shared sync options will be kept.`
        : 'Remove this configuration and its saved connection, schedule and notification settings? Imported hosts will be kept.',
    )
  ) {
    return;
  }
  await perform(async () => {
    await api(`/plugins/${baseID}/configurations/${id}`, {
      method: 'DELETE',
      signal: controller.signal,
    });
    if (mounted) {
      configurations.value = configurations.value.filter(
        (item) => (item.configuration_id || baseID) !== id,
      );
      if (isSelected) {
        const next = configurations.value[0] || null;
        adding.value = !next;
        emit('select', next);
      }
    }
  });
}
</script>

<template>
  <section
    class="mb-5 max-w-xl space-y-4"
    :aria-label="servers ? 'Servers' : 'Plugin configurations'"
    :aria-busy="busy"
  >
    <StatusMessage
      v-if="error"
      variant="error"
    >
      {{ error }}
    </StatusMessage>
    <div>
      <label
        v-if="!servers"
        for="plugin-configuration"
        class="mb-2 block text-sm font-medium"
      >
        Configuration
      </label>
      <div class="flex flex-wrap items-center gap-2">
        <div
          v-if="servers"
          class="flex w-full items-end gap-1 border-b border-border"
        >
          <div
            role="tablist"
            aria-label="Servers"
            class="flex min-w-0 items-end gap-1 overflow-x-auto overflow-y-hidden"
            @keydown="moveTabFocus"
          >
            <div
              v-for="item in configurations"
              :key="item.configuration_id || baseID"
              role="presentation"
              class="flex shrink-0 items-center border-b-2 transition-colors hover:bg-surface-hover/50"
              :class="
                (item.configuration_id || baseID) === selectedID
                  ? 'border-b-accent text-foreground'
                  : 'border-transparent text-muted hover:text-foreground'
              "
            >
              <button
                :id="`server-tab-${item.configuration_id || baseID}`"
                type="button"
                role="tab"
                aria-controls="plugin-server-settings"
                :aria-selected="(item.configuration_id || baseID) === selectedID"
                :tabindex="(item.configuration_id || baseID) === focusedID ? 0 : -1"
                :disabled="busy"
                class="cursor-pointer px-4 py-2.5 text-sm font-medium whitespace-nowrap focus-visible:outline-2 focus-visible:outline-focus focus-visible:outline-offset-[-2px] disabled:cursor-not-allowed disabled:opacity-50"
                @focus="focusedID = item.configuration_id || baseID"
                @click="selectServer(item)"
              >
                {{ item.configuration_name }}
              </button>
              <button
                type="button"
                :aria-label="`Remove server ${item.configuration_name}`"
                :title="`Remove server ${item.configuration_name}`"
                :disabled="busy"
                class="mr-2 inline-flex size-6 cursor-pointer items-center justify-center rounded text-muted hover:bg-surface-hover hover:text-error focus-visible:outline-2 focus-visible:outline-focus disabled:cursor-not-allowed disabled:opacity-50"
                @click="remove(item)"
              >
                <X
                  :size="14"
                  aria-hidden="true"
                />
              </button>
            </div>
          </div>
          <button
            type="button"
            aria-controls="plugin-new-server"
            :aria-expanded="adding"
            :disabled="busy || !ready || configurations.length >= 32"
            class="inline-flex shrink-0 cursor-pointer items-center gap-1.5 border-b-2 border-b-accent px-3 py-2.5 text-sm font-medium whitespace-nowrap text-accent transition-colors hover:bg-surface-hover/50 focus-visible:outline-2 focus-visible:outline-focus focus-visible:outline-offset-[-2px] disabled:cursor-not-allowed disabled:opacity-50"
            @click="toggleAdding"
          >
            <Plus
              :size="14"
              aria-hidden="true"
            />
            New server
          </button>
        </div>
        <select
          v-else
          id="plugin-configuration"
          :value="plugin.configuration_id || baseID"
          :disabled="busy || !configurations.length"
          class="h-[3.125rem] min-w-0 flex-1 rounded-lg border border-border-strong bg-surface px-3.5 py-3 text-sm text-foreground focus:border-focus focus:outline-none focus:ring-3 focus:ring-focus-ring"
          @change="select"
        >
          <option
            v-for="item in configurations"
            :key="item.configuration_id || baseID"
            :value="item.configuration_id || baseID"
          >
            {{ item.configuration_name }}
          </option>
        </select>
        <AppButton
          v-if="!servers"
          variant="secondary"
          :disabled="busy || !configurations.length || configurations.length >= 32"
          @click="toggleAdding"
        >
          Add configuration
        </AppButton>
        <AppButton
          v-if="!servers && plugin.configuration_id"
          variant="secondary"
          :disabled="busy"
          @click="remove()"
        >
          Remove
        </AppButton>
      </div>
    </div>
    <form
      v-if="adding"
      :id="servers ? 'plugin-new-server' : undefined"
      ref="nameForm"
      class="flex items-end gap-3"
      @submit.prevent="create"
      @keydown.esc.stop.prevent="closeAdding"
    >
      <div class="min-w-0 flex-1">
        <label
          for="plugin-configuration-name"
          class="mb-2 block text-sm font-medium"
        >
          {{ servers ? 'Server name' : 'Configuration name' }}
        </label>
        <FormInput
          id="plugin-configuration-name"
          v-model="name"
          class="h-[3.125rem]"
          required
          maxlength="100"
          :disabled="busy"
          placeholder="e.g. Home server"
        />
      </div>
      <AppButton
        type="submit"
        class="h-[3.125rem] shrink-0"
        :disabled="busy || !name.trim()"
      >
        Add
      </AppButton>
    </form>
  </section>
</template>
