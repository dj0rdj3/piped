import { computed, ref } from 'vue';
import type { OutputBuffer, RunView } from '../../lib/contracts.d.ts';
import { appendOutputChunks } from './execution-output.ts';
import { createTerminalSocket } from './terminal-socket.ts';

// Own one selection's socket, reconnect delay and pending paint. Run selection,
// history requests and user commands stay with the session owner.
export function createExecutionStream({
  window,
  alive,
  onOpen,
  onState,
  onAuthError,
  refresh,
  display,
}: {
  window: Window;
  alive: () => boolean;
  onOpen: () => void;
  onState: (state: RunView) => void;
  onAuthError: () => void;
  refresh: (options?: { history?: boolean }) => void;
  display: (buffer: OutputBuffer) => Promise<void>;
}) {
  const phase = ref<'idle' | 'connecting' | 'connected' | 'waiting'>('idle');
  const connected = computed(() => phase.value === 'connected');
  let socket: ReturnType<typeof createTerminalSocket> | null = null;
  let key = '';
  let reconnectTimer: number | undefined;
  let reconnectAttempts = 0;
  let outputFrame: number | undefined;

  function stop() {
    window.cancelAnimationFrame(outputFrame!);
    outputFrame = undefined;
    window.clearTimeout(reconnectTimer);
    reconnectTimer = undefined;
    reconnectAttempts = 0;
    const previous = socket;
    socket = null;
    key = '';
    phase.value = 'idle';
    previous?.close();
  }

  function open(url: string, identity: string, buffer: OutputBuffer) {
    const current = createTerminalSocket({
      url,
      onOpen() {
        if (socket === current) {
          phase.value = 'connected';
          reconnectAttempts = 0;
          onOpen();
        }
      },
      onOutput(chunks) {
        if (socket === current) {
          appendOutputChunks(buffer, chunks);
          outputFrame ??= window.requestAnimationFrame(flushDisplay);
        }
      },
      onState(result) {
        if (socket === current) {
          onState(result);
        }
      },
      onComplete() {
        if (socket === current) {
          flushDisplay();
          buffer.complete = true;
          if (!buffer.hasEarlier) {
            stop();
            refresh();
          }
        }
      },
      onClose() {
        if (socket !== current || !alive()) {
          return;
        }
        flushDisplay();
        socket = null;
        key = '';
        phase.value = 'waiting';
        const delay = Math.min(1000 * 2 ** reconnectAttempts++, 10000);
        reconnectTimer = window.setTimeout(() => {
          reconnectTimer = undefined;
          phase.value = 'idle';
          refresh({ history: false });
        }, delay);
      },
      onAuthError() {
        if (socket === current) {
          onAuthError();
        }
      },
    });
    key = identity;
    socket = current;
    phase.value = 'connecting';

    function flushDisplay() {
      window.cancelAnimationFrame(outputFrame!);
      outputFrame = undefined;
      if (socket !== current || !alive()) {
        return;
      }
      void display(buffer);
    }
  }

  return {
    connected,
    open,
    stop,
    get current() {
      return socket;
    },
    get key() {
      return key;
    },
    get waiting() {
      return reconnectTimer !== undefined;
    },
  };
}
