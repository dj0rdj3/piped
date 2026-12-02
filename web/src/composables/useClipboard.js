import { onUnmounted, ref } from 'vue';

// Clipboard feedback belongs to the dialog that requested the copy.
export function useClipboard(readText, error, fallbackMessage) {
  const copying = ref(false);
  const copied = ref(false);
  let mounted = true;
  let timer;

  onUnmounted(() => {
    mounted = false;
    window.clearTimeout(timer);
  });

  async function copy() {
    if (!mounted || copying.value) {
      return;
    }
    const text = readText();
    if (!text) {
      return;
    }
    copying.value = true;
    error.value = '';
    try {
      await navigator.clipboard.writeText(text);
      if (mounted) {
        window.clearTimeout(timer);
        copied.value = true;
        timer = window.setTimeout(() => {
          copied.value = false;
        }, 2000);
      }
    } catch {
      if (mounted) {
        error.value = fallbackMessage;
      }
    } finally {
      copying.value = false;
    }
  }

  return { copy, copying, copied };
}
