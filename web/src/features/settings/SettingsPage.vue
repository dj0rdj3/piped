<script setup lang="ts">
import { computed, onUnmounted, reactive, ref } from 'vue';
import { Check, LoaderCircle } from '@lucide/vue';
import AppButton from '../../components/ui/AppButton.vue';
import PageHeading from '../../components/ui/PageHeading.vue';
import StatusMessage from '../../components/ui/StatusMessage.vue';
import TerminalOutput from '../executions/TerminalOutput.vue';
import { api } from '../../lib/api.ts';
import { registerUnsavedChanges } from '../../lib/unsaved-changes.ts';
import { accentColors } from './accent-colors.ts';
import { defaultSettings, terminalFonts } from './terminal-settings.ts';

const props = defineProps({ currentUser: { type: Object, required: true } });
const emit = defineEmits(['open-navigation', 'saved', 'signed-out']);
const settings = reactive({ ...defaultSettings, ...props.currentUser.settings });
const savedSettings = ref({ ...settings });
const busy = ref(false);
const error = ref('');
const notice = ref('');
const dirty = computed(
  () =>
    settings.accent_color !== savedSettings.value.accent_color ||
    settings.terminal_font !== savedSettings.value.terminal_font ||
    settings.terminal_font_size !== savedSettings.value.terminal_font_size,
);
const valid = computed(
  () =>
    accentColors.some((color) => color.value === settings.accent_color) &&
    terminalFonts.some((font) => font.value === settings.terminal_font) &&
    Number.isInteger(settings.terminal_font_size) &&
    settings.terminal_font_size >= 10 &&
    settings.terminal_font_size <= 32,
);
const controller = new AbortController();
const unregister = registerUnsavedChanges(() => busy.value || dirty.value, window);
onUnmounted(() => {
  controller.abort();
  unregister();
});

async function save() {
  if (busy.value || !dirty.value || !valid.value) {
    return;
  }
  busy.value = true;
  error.value = '';
  notice.value = '';
  try {
    const result = await api('/settings', {
      method: 'PUT',
      body: { ...settings },
      signal: controller.signal,
    });
    if (controller.signal.aborted) {
      return;
    }
    savedSettings.value = { ...result.settings };
    Object.assign(settings, result.settings);
    emit('saved', result.settings);
    notice.value = 'Settings saved.';
  } catch (caught) {
    const err = caught as import('../../lib/contracts.d.ts').ErrorDetails;
    if (controller.signal.aborted) {
      return;
    }
    if (err.status === 401) {
      emit('signed-out');
    } else {
      error.value = err.message;
    }
  } finally {
    if (!controller.signal.aborted) {
      busy.value = false;
    }
  }
}
</script>

<template>
  <main class="mx-auto w-full max-w-[86rem] p-6 max-[780px]:p-[1.1rem]">
    <PageHeading
      title="Settings"
      title-id="settings-title"
      @open-navigation="emit('open-navigation')"
    />
    <form
      class="overflow-hidden rounded-[.65rem] border border-border bg-surface shadow-sm shadow-black/5 dark:shadow-black/20"
      :data-accent="settings.accent_color"
      aria-labelledby="settings-title"
      :aria-busy="busy"
      @submit.prevent="save"
      @input="notice = ''"
      @change="notice = ''"
    >
      <section aria-labelledby="appearance-settings-title">
        <div class="border-b border-border px-5 py-4">
          <h2
            id="appearance-settings-title"
            class="text-base font-[550]"
          >
            Appearance
          </h2>
        </div>
        <fieldset class="p-5">
          <legend class="float-left mb-3 w-full text-sm font-[550]">Accent color</legend>
          <div class="clear-both grid grid-cols-2 gap-3 sm:grid-cols-3 xl:grid-cols-6">
            <label
              v-for="color in accentColors"
              :key="color.value"
              class="relative cursor-pointer"
            >
              <input
                v-model="settings.accent_color"
                type="radio"
                name="accent-color"
                :value="color.value"
                :disabled="busy"
                class="peer sr-only"
              />
              <span
                class="flex items-center gap-2.5 rounded-lg border border-border-strong px-3 py-3 text-sm hover:bg-surface-hover peer-checked:border-accent-text peer-checked:bg-surface-muted peer-focus-visible:outline-3 peer-focus-visible:outline-offset-4 peer-focus-visible:outline-focus peer-disabled:cursor-not-allowed peer-disabled:opacity-50"
              >
                <span
                  :data-accent="color.value"
                  class="grid size-6 shrink-0 place-items-center rounded-full bg-accent text-accent-foreground"
                >
                  <Check
                    v-if="settings.accent_color === color.value"
                    :size="16"
                    aria-hidden="true"
                  />
                </span>
                {{ color.label }}
              </span>
            </label>
          </div>
        </fieldset>
      </section>
      <div class="border-y border-border px-5 py-4">
        <h2
          id="terminal-settings-title"
          class="text-base font-[550]"
        >
          Terminal
        </h2>
      </div>
      <div class="space-y-5 p-5">
        <div class="grid grid-cols-[minmax(0,1fr)_8rem] gap-4 max-[480px]:grid-cols-1">
          <div>
            <label
              for="terminal-font"
              class="mb-2 block text-sm font-[550]"
            >
              Font
            </label>
            <select
              id="terminal-font"
              v-model="settings.terminal_font"
              class="min-h-[2.9rem] w-full rounded-lg border border-border-strong bg-surface px-3.5 py-3 text-foreground focus:border-focus focus:outline-none focus:ring-3 focus:ring-focus-ring"
              aria-describedby="terminal-font-help"
              :disabled="busy"
            >
              <option
                v-for="font in terminalFonts"
                :key="font.value"
                :value="font.value"
              >
                {{ font.label }}
              </option>
            </select>
            <p
              id="terminal-font-help"
              class="mt-1.5 text-xs text-muted"
            >
              Uses fonts installed on your device, with a monospace fallback.
            </p>
          </div>
          <div>
            <label
              for="terminal-font-size"
              class="mb-2 block text-sm font-[550]"
            >
              Size (px)
            </label>
            <input
              id="terminal-font-size"
              v-model.number="settings.terminal_font_size"
              class="min-h-[2.9rem] w-full rounded-lg border border-border-strong bg-surface px-3.5 py-3 text-foreground focus:border-focus focus:outline-none focus:ring-3 focus:ring-focus-ring"
              type="number"
              min="10"
              max="32"
              step="1"
              required
              :disabled="busy"
            />
          </div>
        </div>
        <div>
          <p class="mb-2 text-sm font-[550]">Preview</p>
          <div class="h-44 min-w-0">
            <TerminalOutput
              :settings="settings"
              :following="false"
              label="Terminal font preview"
              :text="'piped@host:~$ printf \'Hello, world!\\n\'\nHello, world!\n\nProcess completed with exit code 0.'"
            />
          </div>
        </div>
        <StatusMessage
          v-if="error"
          variant="error"
        >
          {{ error }}
        </StatusMessage>
        <StatusMessage v-if="notice">{{ notice }}</StatusMessage>
      </div>
      <div class="flex justify-end border-t border-border px-5 py-4">
        <AppButton
          type="submit"
          variant="primary"
          :disabled="busy || !dirty || !valid"
        >
          <LoaderCircle
            v-if="busy"
            class="motion-safe:animate-spin"
            :size="17"
          />
          {{ busy ? 'Saving...' : 'Save settings' }}
        </AppButton>
      </div>
    </form>
  </main>
</template>
