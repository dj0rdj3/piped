import { setSelectSelection, workerWindow } from './remote-worker-dom.ts';
import { RemoteMutationObserver } from '@remote-dom/core/elements';
import { boundedViewPacket, remoteEvents } from './remote-view-policy.ts';

export interface PluginWorkerHost {
  postMessage(packet: unknown): void;
  addEventListener(type: 'message', listener: (event: MessageEvent) => void): void;
}

export function startPluginWorker(host: PluginWorkerHost, markup: string) {
  let started = false;
  let sequence = 0;
  const pending = new Map<
    number,
    {
      resolve: (value: unknown) => void;
      reject: (error: Error) => void;
      timer: ReturnType<typeof setTimeout>;
    }
  >();
  const observer = new RemoteMutationObserver({
    mutate: (records) => host.postMessage({ type: 'render', records }),
    call: () => {
      throw new Error('Browser methods are not available to plugin code.');
    },
  });
  let resolveReady: (theme: unknown) => void;
  const ready = new Promise((resolve) => {
    resolveReady = resolve;
  });
  const sdk = Object.freeze({
    ready,
    async setDirty(dirty: boolean) {
      await ready;
      host.postMessage({ type: 'dirty', dirty: !!dirty });
    },
    async invoke(action: string, input = {}) {
      await ready;
      if (
        typeof action !== 'string' ||
        !input ||
        typeof input !== 'object' ||
        Array.isArray(input) ||
        !boundedViewPacket(input, 65536)
      ) {
        throw new Error('Plugin input must be a bounded JSON object.');
      }
      if (pending.size >= 4) {
        throw new Error('Too many pending plugin requests.');
      }
      return new Promise((resolve, reject) => {
        const id = ++sequence;
        const timer = setTimeout(() => {
          pending.delete(id);
          reject(new Error('Plugin request timed out.'));
        }, 10000);
        pending.set(id, { resolve, reject, timer });
        try {
          host.postMessage({ type: 'invoke', id, action, input });
        } catch (error) {
          pending.delete(id);
          clearTimeout(timer);
          reject(error);
        }
      });
    },
  });
  Object.assign(workerWindow, { PipedPlugin: sdk });
  Object.assign(globalThis, { PipedPlugin: sdk });
  workerWindow.document.body.innerHTML = markup;
  // Remote DOM's observer types use the browser Node interface; the library's
  // virtual DOM implements the subset consumed by the observer.
  observer.observe(workerWindow.document.body as unknown as Node);

  host.addEventListener('message', ({ data }) => {
    if (!boundedViewPacket(data, 4 * 1024 * 1024)) {
      return;
    }
    if (data?.type === 'result') {
      const request = pending.get(data.id);
      if (request) {
        pending.delete(data.id);
        clearTimeout(request.timer);
        if (typeof data.error === 'string') {
          request.reject(new Error(data.error));
        } else {
          request.resolve(data.data);
        }
      }
      return;
    }
    if (
      data?.type === 'event' &&
      started &&
      remoteEvents.includes(data.event) &&
      /^\d{1,10}$/.test(data.node)
    ) {
      const target = workerWindow.document.querySelector(`[data-piped-node="${data.node}"]`);
      if (target) {
        if (target.localName === 'select') {
          const options = target.querySelectorAll('option');
          if (
            !Array.isArray(data.selectedIndices) ||
            (!target.hasAttribute('multiple') && data.selectedIndices.length > 1) ||
            !data.selectedIndices.every(
              (index: unknown) =>
                typeof index === 'number' &&
                Number.isInteger(index) &&
                index >= 0 &&
                index < options.length,
            )
          ) {
            return;
          }
          setSelectSelection(target, data.selectedIndices);
        } else if (typeof data.value === 'string' && data.value.length <= 65536) {
          target.value = data.value;
          target.checked = data.checked === true;
        }
        const event = new workerWindow.Event(data.event, { bubbles: true, cancelable: true });
        Object.assign(event, {
          key: data.key,
          ctrlKey: data.ctrlKey,
          altKey: data.altKey,
          shiftKey: data.shiftKey,
          metaKey: data.metaKey,
        });
        target.dispatchEvent(event);
      }
      return;
    }
    if (started || data?.type !== 'init') {
      return;
    }
    started = true;
    resolveReady(data.theme);
    workerWindow.document.dispatchEvent(new workerWindow.Event('DOMContentLoaded'));
    workerWindow.dispatchEvent(new workerWindow.Event('load'));
  });
}
