import { createPluginRenderer } from './remote-view-renderer.ts';
import { boundedViewPacket, remoteEvents } from './remote-view-policy.ts';

interface DocumentSDK {
  ready: Promise<Record<string, string>>;
  setDirty(dirty: boolean): Promise<void>;
  invoke(action: string, input: Record<string, unknown>): Promise<unknown>;
}

// Only this trusted code runs in the real, opaque-origin iframe. Package code
// receives a separate worker and cannot access this document or its SDK port.
export async function start(documentSource: string) {
  const sdk = (window as unknown as { PipedPlugin: DocumentSDK }).PipedPlugin;
  const theme = await sdk.ready;
  // Template contents are inert. They are inspected here, never adopted into
  // the browser DOM. Even a forged worker packet passes the renderer allowlist.
  const template = document.createElement('template');
  template.innerHTML = documentSource;
  const scripts: string[] = [];
  for (const script of template.content.querySelectorAll('script')) {
    if (script.src || script.type === 'module') {
      throw new Error('Custom views require inline classic scripts.');
    }
    if (!script.type || ['text/javascript', 'application/javascript'].includes(script.type)) {
      scripts.push(script.textContent || '');
      script.remove();
    }
  }
  const handlers: string[] = [];
  for (const element of template.content.querySelectorAll('*')) {
    const identifier = String(handlers.length);
    for (const attribute of [...element.attributes]) {
      const event = attribute.name.slice(2);
      if (
        attribute.name.startsWith('on') &&
        remoteEvents.includes(event as (typeof remoteEvents)[number])
      ) {
        element.setAttribute('data-piped-handler', identifier);
        // This source is part of the package's worker program, never a script
        // in the real renderer. Compile initial inline handlers without eval.
        handlers.push(
          `document.querySelector('[data-piped-handler="${identifier}"]').addEventListener('${event}',function(event){\n${attribute.value}\n});\n`,
        );
        element.removeAttribute(attribute.name);
      }
    }
  }
  const root = document.createElement('div');
  document.body.append(root);
  // Package scripts are ordinary top-level worker scripts. They share their
  // classic-script globals without evaluating code in the renderer's realm.
  const bootstrap = `\n;PipedPluginWorker.startPluginWorker(globalThis, ${JSON.stringify(template.innerHTML)});\n`;
  const url = URL.createObjectURL(
    new Blob([__PIPED_PLUGIN_WORKER__, bootstrap, handlers.join('\n'), scripts.join('\n;\n')], {
      type: 'text/javascript',
    }),
  );
  const worker = new Worker(url);
  let closed = false;
  const renderer = createPluginRenderer(root, (packet) => worker.postMessage(packet));
  let count = 0;
  let windowStart = Date.now();

  function close() {
    closed = true;
    worker.terminate();
    URL.revokeObjectURL(url);
    renderer.close();
  }

  function fail() {
    if (closed) {
      return;
    }
    close();
    root.textContent =
      'The custom view could not continue (plugin_view_failed). Reload the view to try again.';
  }

  worker.addEventListener('error', (event) => {
    event.preventDefault();
    fail();
  });
  worker.addEventListener('message', async ({ data }) => {
    if (closed) {
      return;
    }
    if (Date.now() - windowStart >= 1000) {
      count = 0;
      windowStart = Date.now();
    }
    if (++count > 256 || !boundedViewPacket(data)) {
      fail();
      return;
    }
    try {
      if (data?.type === 'render') {
        renderer.mutate(data.records);
      } else if (data?.type === 'dirty' && typeof data.dirty === 'boolean') {
        await sdk.setDirty(data.dirty);
      } else if (
        data?.type === 'invoke' &&
        Number.isSafeInteger(data.id) &&
        data.id > 0 &&
        typeof data.action === 'string' &&
        data.input &&
        typeof data.input === 'object' &&
        !Array.isArray(data.input) &&
        boundedViewPacket(data.input, 65536)
      ) {
        let result;
        try {
          result = { type: 'result', id: data.id, data: await sdk.invoke(data.action, data.input) };
        } catch (error) {
          result = { type: 'result', id: data.id, error: (error as Error).message };
        }
        if (!closed) {
          worker.postMessage(result);
        }
      }
    } catch {
      fail();
    }
  });
  window.addEventListener('pagehide', close, { once: true });

  worker.postMessage({ type: 'init', theme });
}
