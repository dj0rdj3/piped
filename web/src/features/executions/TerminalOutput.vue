<script setup lang="ts">
import type { PropType } from 'vue';
import type { UserSettings } from '../../lib/contracts.d.ts';
import { computed, inject, nextTick, onMounted, onUnmounted, ref, watch } from 'vue';
import { defaultSettings, terminalStyle, userSettingsKey } from '../settings/terminal-settings.ts';
import { createTerminalLayout } from './terminal-layout.ts';

const props = defineProps({
  text: { type: String, required: true },
  settings: { type: Object as PropType<UserSettings>, default: null },
  label: { type: String, default: 'Host terminal output' },
  following: { type: Boolean, default: true },
});
const accountSettings = inject(userSettingsKey, ref(defaultSettings));
const typography = computed(() => terminalStyle(props.settings ?? accountSettings.value));
const fontRevision = ref(0);
let measuredFont = '';
const element = ref<HTMLElement | null>(null);
const columns = ref(120);
const lineHeight = ref(19.5);
const viewportHeight = ref(400);
const scrollTop = ref(0);
const revision = ref(0);
const layout = createTerminalLayout();
let observer: ResizeObserver | undefined;
let context: CanvasRenderingContext2D | null;
let mounted = false;
let characterWidth = 7.2;
const glyphWidths = new Map<string, number>();
const rowCount = computed(() => {
  void revision.value;
  return layout.count;
});
// Browsers cap element height. Scale the scrollbar for exceptionally long logs,
// while the visible rows keep their normal font size and reading position.
const contentHeight = computed(() => Math.min(8000000, rowCount.value * lineHeight.value));
const scale = computed(() =>
  Math.max(
    1,
    (rowCount.value * lineHeight.value + 24 - viewportHeight.value) /
      Math.max(1, contentHeight.value + 24 - viewportHeight.value),
  ),
);
const first = computed(() =>
  Math.max(0, Math.floor((scrollTop.value * scale.value - 12) / lineHeight.value) - 30),
);
const visible = computed(() => {
  void revision.value;
  return layout.window(first.value, Math.ceil(viewportHeight.value / lineHeight.value) + 60);
});

watch(
  () => [props.text, columns.value, fontRevision.value],
  async ([, , font], previous) => {
    const terminal = element.value!;
    const physicalTop = terminal?.scrollTop || 0;
    const previousScale = scale.value;
    const previousTop = physicalTop * previousScale;
    layout.update(props.text, columns.value, measureGlyph, font !== previous?.[2]);
    revision.value++;
    await nextTick();
    if (mounted && terminal === element.value && terminal) {
      if (props.following) {
        terminal.scrollTop = terminal.scrollHeight;
      } else if (previousScale !== scale.value && terminal.scrollTop === physicalTop) {
        terminal.scrollTop = previousTop / scale.value;
      }
      scrollTop.value = terminal.scrollTop;
    }
  },
  { immediate: true, flush: 'sync' },
);

watch(
  typography,
  () => {
    if (mounted) {
      measure();
    }
  },
  { flush: 'post' },
);

onMounted(() => {
  mounted = true;
  context = document.createElement('canvas').getContext('2d');
  observer = new window.ResizeObserver(measure);
  observer.observe(element.value!);
  measure();
});
onUnmounted(() => {
  mounted = false;
  observer?.disconnect();
});
defineExpose({ element, capturePosition, measureRows, restorePosition });

function capturePosition() {
  return { top: (element.value?.scrollTop || 0) * scale.value, rows: rowCount.value };
}

function measureRows(text: string) {
  const measured = createTerminalLayout();
  measured.update(text, columns.value, measureGlyph);
  return measured.count;
}

function restorePosition(
  previous: { top: number; rows: number },
  fullRows: number,
  forward: boolean,
) {
  const terminal = element.value;
  if (!terminal) {
    return;
  }
  const shift = forward ? rowCount.value - fullRows : fullRows - previous.rows;
  terminal.scrollTop = Math.max(0, (previous.top + shift * lineHeight.value) / scale.value);
  scrollTop.value = terminal.scrollTop;
}

function measure() {
  const terminal = element.value!;
  const style = window.getComputedStyle(terminal);
  const font = `${style.fontSize} ${style.fontFamily}`;
  const fontChanged = font !== measuredFont;
  measuredFont = font;
  if (context) {
    context.font = font;
    characterWidth = context.measureText('0').width || 7.2;
    glyphWidths.clear();
  }
  columns.value = Math.max(1, Math.floor((terminal.clientWidth - 24) / characterWidth));
  lineHeight.value = Number.parseFloat(style.lineHeight) || 19.5;
  viewportHeight.value = terminal.clientHeight;
  if (fontChanged) {
    fontRevision.value++;
  }
}

function measureGlyph(segment: string): number {
  if (!context) {
    return 1;
  }
  if (glyphWidths.has(segment)) {
    return glyphWidths.get(segment)!;
  }
  const width = Math.max(0, context.measureText(segment).width / characterWidth);
  if (glyphWidths.size < 1024) {
    glyphWidths.set(segment, width);
  }
  return width;
}

function onKey(event: KeyboardEvent) {
  const movement = (
    {
      ArrowUp: -lineHeight.value,
      ArrowDown: lineHeight.value,
      PageUp: -viewportHeight.value,
      PageDown: viewportHeight.value,
    } as Record<string, number>
  )[event.key];
  if (movement === undefined && event.key !== 'Home' && event.key !== 'End') {
    return;
  }
  event.preventDefault();
  const terminal = element.value!;
  if (event.key === 'Home') {
    terminal.scrollTop = 0;
  } else if (event.key === 'End') {
    terminal.scrollTop = terminal.scrollHeight;
  } else {
    terminal.scrollTop += movement! / scale.value;
  }
  scrollTop.value = terminal.scrollTop;
}
</script>

<template>
  <div
    ref="element"
    tabindex="0"
    :aria-label="label"
    :style="typography"
    class="h-full max-w-full overflow-auto overscroll-contain rounded-md bg-neutral-950 p-3 font-mono text-xs leading-relaxed text-neutral-100 [overflow-anchor:none]"
    @scroll.passive="scrollTop = ($event.target as HTMLElement).scrollTop"
    @keydown="onKey"
  >
    <div
      class="relative"
      :style="{ height: `${contentHeight}px` }"
    >
      <pre
        class="absolute m-0 [font-family:inherit] [font-size:inherit] [line-height:inherit] whitespace-pre"
        :style="{ top: `${first * lineHeight - scrollTop * (scale - 1)}px` }"
        >{{ visible }}</pre>
    </div>
  </div>
</template>
