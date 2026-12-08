<script setup lang="ts">
import type { PropType } from 'vue';
import type {
  PluginPackage,
  PluginView,
  PluginComponent,
  PluginInvoke,
} from '../../lib/contracts.d.ts';
import { computed, onBeforeUnmount, onMounted, ref } from 'vue';
import { connectPluginFrame } from './frame-bridge.ts';
import { registerUnsavedChanges } from '../../lib/unsaved-changes.ts';
import StatusMessage from '../../components/ui/StatusMessage.vue';

const props = defineProps({
  plugin: { type: Object as PropType<PluginPackage>, required: true },
  view: { type: Object as PropType<PluginView>, required: true },
  component: { type: Object as PropType<PluginComponent>, required: true },
  invoke: { type: Function as PropType<PluginInvoke>, required: true },
});
const frame = ref<(HTMLIFrameElement & { connectionAllowlist?: string }) | null>(null);
const blocked = ref(false);
const documentToken = window.crypto.randomUUID();
const source = computed(
  () =>
    `/api/plugins/${props.plugin.configuration_id || props.plugin.manifest.id}/views/${props.view.id}/${props.component.id}`,
);
let disconnect = () => {};
let dirty = false;
const stopGuard = registerUnsavedChanges(() => dirty, window);
onMounted(() => {
  // An unknown HTML attribute is inert. Require its native reflected IDL value
  // before fetching any package HTML, and let the server verify the UA's proof.
  if (frame.value?.connectionAllowlist !== '()') {
    blocked.value = true;
    return;
  }
  disconnect = connectPluginFrame(
    frame.value,
    props.plugin,
    { path: source.value, token: documentToken },
    props.invoke,
    window,
    (value) => {
      dirty = value;
    },
  );
  // Install navigation and handshake listeners before loading the document.
  frame.value.src = `${source.value}#${documentToken}`;
});
onBeforeUnmount(() => {
  disconnect();
  stopGuard();
});
</script>

<template>
  <StatusMessage v-if="blocked">
    This custom view is unavailable because your browser cannot enforce plugin network isolation.
  </StatusMessage>
  <iframe
    v-else
    ref="frame"
    :title="component.label"
    sandbox="allow-scripts"
    connectionallowlist="()"
    referrerpolicy="no-referrer"
    allow="
      camera 'none';
      microphone 'none';
      geolocation 'none';
      clipboard-read 'none';
      clipboard-write 'none';
    "
    :style="{ height: `${component.height}px` }"
    class="block w-full rounded-lg border border-border bg-surface"
  />
</template>
