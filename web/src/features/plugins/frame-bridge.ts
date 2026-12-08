import type { PluginPackage, PluginInvoke } from '../../lib/contracts.d.ts';
const maxBytes = 64 * 1024;

// WindowProxy identity survives navigation. Challenge each loaded document and
// accept its own port; never transfer authority through a wildcard message.
export function connectPluginFrame(
  frame: HTMLIFrameElement,
  plugin: PluginPackage,
  identity: { path: string; token: string },
  invoke: PluginInvoke,
  browser = window,
  onDirty: (dirty: boolean) => void = () => {},
) {
  const documentPath = identity.path;
  let documentToken = identity.token;
  let connection: { port: MessagePort; controller: AbortController; busy: boolean } | null = null;
  let challenge = '';
  let disposed = false;
  let count = 0;
  let windowStart = Date.now();

  function acceptMessage() {
    if (Date.now() - windowStart >= 60000) {
      count = 0;
      windowStart = Date.now();
    }
    count++;
    return count <= 30;
  }

  function revoke() {
    if (connection) {
      connection.controller.abort();
      connection.port.onmessage = null;
      connection.port.close();
      connection = null;
    }
  }

  function load() {
    if (disposed) {
      return;
    }
    revoke();
    challenge = browser.crypto.randomUUID();
    // A replacement document receives only a fresh challenge, never a port.
    frame.contentWindow!.postMessage({ type: 'piped-plugin-connect', challenge }, '*');
  }

  function ready(event: MessageEvent) {
    if (
      disposed ||
      event.source !== frame.contentWindow ||
      event.origin !== 'null' ||
      event.data?.document !== documentPath ||
      event.data.token !== documentToken
    ) {
      return;
    }
    if (event.data.type === 'piped-plugin-restore') {
      if (acceptMessage()) {
        // A bfcache document's SDK is permanently closed. Reload it through
        // the parent so it receives a new document and a new capability.
        revoke();
        challenge = '';
        documentToken = browser.crypto.randomUUID();
        frame.src = `${documentPath}#${documentToken}`;
      }
      return;
    }
    if (
      connection ||
      !challenge ||
      event.data?.type !== 'piped-plugin-ready' ||
      event.data.challenge !== challenge ||
      event.ports?.length !== 1
    ) {
      return;
    }
    const current = {
      port: event.ports[0],
      controller: new AbortController(),
      busy: false,
    };
    connection = current;
    const active = () => !disposed && connection === current;
    current.port.onmessage = async ({ data }) => {
      if (!active()) {
        return;
      }
      if (!acceptMessage()) {
        return;
      }
      let remaining = maxBytes;
      try {
        JSON.stringify(data, (key, value) => {
          remaining -= 16 + key.length * 2 + (typeof value === 'string' ? value.length * 2 : 0);
          if (remaining < 0) {
            throw new Error('Plugin message is too large.');
          }
          return value;
        });
      } catch {
        return;
      }
      if (data?.type === 'dirty' && typeof data.dirty === 'boolean') {
        onDirty(data.dirty);
        return;
      }
      if (
        !Number.isSafeInteger(data?.id) ||
        data.id < 1 ||
        !plugin.manifest.actions.includes(data.action) ||
        !data.input ||
        typeof data.input !== 'object' ||
        Array.isArray(data.input)
      ) {
        return;
      }
      if (current.busy) {
        current.port.postMessage({ id: data.id, error: 'Plugin execution is busy.' });
        return;
      }
      current.busy = true;
      try {
        const result = await invoke(data.action, data.input, current.controller.signal);
        if (active()) {
          current.port.postMessage({ id: data.id, data: result });
        }
      } catch (caught) {
        const error = caught as import('../../lib/contracts.d.ts').ErrorDetails;
        if (active()) {
          current.port.postMessage({ id: data.id, error: error.message });
        }
      } finally {
        current.busy = false;
      }
    };
    const style = browser.getComputedStyle?.(frame);
    const theme: Record<string, string> = {};
    for (const name of [
      'page',
      'surface',
      'surface-muted',
      'foreground',
      'muted',
      'border',
      'accent',
      'accent-foreground',
      'focus',
    ]) {
      theme[`--color-${name}`] = style?.getPropertyValue(`--color-${name}`) || '';
    }
    current.port.postMessage({ type: 'piped-plugin-init', theme });
  }

  browser.addEventListener('message', ready);
  frame.addEventListener('load', load);
  return () => {
    disposed = true;
    challenge = '';
    revoke();
    browser.removeEventListener('message', ready);
    frame.removeEventListener('load', load);
  };
}
