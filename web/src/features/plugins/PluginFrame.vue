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

const props = defineProps({
  plugin: { type: Object as PropType<PluginPackage>, required: true },
  view: { type: Object as PropType<PluginView>, required: true },
  component: { type: Object as PropType<PluginComponent>, required: true },
  invoke: { type: Function as PropType<PluginInvoke>, required: true },
});
const frame = ref<HTMLIFrameElement | null>(null);
const documentToken = window.crypto.randomUUID();
const source = computed(
  () =>
    `/api/plugins/${props.plugin.configuration_id || props.plugin.manifest.id}/views/${props.view.id}/${props.component.id}`,
);
let disconnect = () => {};
let dirty = false;
const stopGuard = registerUnsavedChanges(() => dirty, window);
onMounted(() => {
  disconnect = connectPluginFrame(
    frame.value!,
    props.plugin,
    { path: source.value, token: documentToken },
    props.invoke,
    window,
    (value) => {
      dirty = value;
    },
  );
  // Install navigation and handshake listeners before loading the document.
  frame.value!.src = `${source.value}#${documentToken}`;
});
onBeforeUnmount(() => {
  disconnect();
  stopGuard();
});
</script>

<template>
  <iframe
    ref="frame"
    :title="component.label"
    sandbox="allow-scripts"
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
