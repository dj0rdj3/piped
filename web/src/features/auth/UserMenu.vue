<script setup lang="ts">
import { onMounted, onUnmounted, ref } from 'vue';
import { ChevronUp, LoaderCircle, LogOut, Settings } from '@lucide/vue';

defineProps({
  user: { type: Object, required: true },
  loggingOut: { type: Boolean, default: false },
  settingsActive: { type: Boolean, default: false },
});
const emit = defineEmits(['navigate', 'logout']);
const open = ref(false);
const container = ref<HTMLElement | null>(null);
const trigger = ref<HTMLButtonElement | null>(null);

function navigate(event: MouseEvent) {
  emit('navigate', event, '/settings');
  close();
}

function close() {
  open.value = false;
}

function outside(event: Pick<Event, 'target'>) {
  if (!container.value?.contains(event.target as Node)) {
    close();
  }
}

function escape(event: KeyboardEvent) {
  if (open.value && event.key === 'Escape') {
    event.preventDefault();
    event.stopPropagation();
    close();
    trigger.value?.focus();
  }
}

onMounted(() => window.addEventListener('pointerdown', outside));
onUnmounted(() => window.removeEventListener('pointerdown', outside));
defineExpose({ close });
</script>

<template>
  <div
    ref="container"
    class="relative mt-auto border-t border-border"
    @keydown="escape"
    @focusout="outside({ target: $event.relatedTarget })"
  >
    <button
      ref="trigger"
      type="button"
      class="flex w-full cursor-pointer items-center gap-2.5 px-4 py-3.5 text-left hover:bg-surface-hover focus-visible:outline-3 focus-visible:-outline-offset-3 focus-visible:outline-focus"
      aria-label="User menu"
      aria-controls="user-menu"
      :aria-expanded="open"
      @click="open = !open"
    >
      <span
        class="grid size-[2.1rem] shrink-0 place-items-center rounded-full border border-border bg-surface-muted text-xs font-[550] text-muted"
      >
        {{ user.username.slice(0, 2).toUpperCase() }}
      </span>
      <strong class="min-w-0 flex-1 truncate text-sm font-[550]">{{ user.username }}</strong>
      <ChevronUp
        :size="17"
        class="shrink-0 text-muted"
        :class="{ 'rotate-180': open }"
      />
    </button>
    <div
      v-if="open"
      id="user-menu"
      class="absolute inset-x-3 bottom-full mb-2 rounded-lg border border-border bg-surface p-1 shadow-lg shadow-black/15 dark:shadow-black/40"
    >
      <a
        href="/settings"
        class="flex items-center gap-2.5 rounded-md px-3 py-2.5 text-sm text-foreground no-underline hover:bg-surface-hover focus-visible:outline-3 focus-visible:outline-focus"
        :aria-current="settingsActive ? 'page' : undefined"
        @click="navigate"
      >
        <Settings :size="17" />
        Settings
      </a>
      <button
        type="button"
        class="flex w-full cursor-pointer items-center gap-2.5 rounded-md px-3 py-2.5 text-left text-sm text-foreground enabled:hover:bg-surface-hover focus-visible:outline-3 focus-visible:outline-focus disabled:cursor-not-allowed disabled:opacity-50"
        :disabled="loggingOut"
        @click="emit('logout')"
      >
        <LoaderCircle
          v-if="loggingOut"
          class="motion-safe:animate-spin"
          :size="17"
        />
        <LogOut
          v-else
          :size="17"
        />
        {{ loggingOut ? 'Signing out...' : 'Logout' }}
      </button>
    </div>
  </div>
</template>
