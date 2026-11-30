(() => {
  const configuration = JSON.parse(document.currentScript.dataset.piped);
  // Instance tokens stay in the intended URL fragment, out of HTTP requests.
  const documentToken = window.location.hash.slice(1);
  const channel = new window.MessageChannel();
  const port = channel.port1;
  let sequence = 0;
  let connected = false;
  let closed = false;
  const pending = new Map();
  let resolveReady;
  let rejectReady;
  const ready = new Promise((resolve, reject) => {
    resolveReady = resolve;
    rejectReady = reject;
  });
  // Directly opened documents have no bridge and may never consume ready.
  ready.catch(() => {});

  function close() {
    if (closed) {
      return;
    }
    closed = true;
    port.close();
    window.removeEventListener('message', connect);
    rejectReady(new Error('Plugin document closed.'));
    for (const entry of pending.values()) {
      window.clearTimeout(entry.timer);
      entry.reject(new Error('Plugin document closed.'));
    }
    pending.clear();
  }

  function connect(event) {
    if (
      closed ||
      connected ||
      event.source !== window.parent ||
      event.origin !== configuration.origin ||
      event.data?.type !== 'piped-plugin-connect' ||
      typeof event.data.challenge !== 'string' ||
      event.data.challenge.length !== 36 ||
      event.ports.length !== 0
    ) {
      return;
    }
    connected = true;
    window.removeEventListener('message', connect);
    window.parent.postMessage(
      {
        type: 'piped-plugin-ready',
        challenge: event.data.challenge,
        document: configuration.document,
        token: documentToken,
      },
      configuration.origin,
      [channel.port2],
    );
  }

  port.onmessage = ({ data }) => {
    if (closed) {
      return;
    }
    if (data?.type === 'piped-plugin-init') {
      for (const [name, value] of Object.entries(data.theme || {})) {
        if (name.startsWith('--color-') && typeof value === 'string') {
          document.documentElement.style.setProperty(name, value);
        }
      }
      resolveReady(data.theme || {});
      return;
    }
    const entry = pending.get(data?.id);
    if (!entry) {
      return;
    }
    pending.delete(data.id);
    window.clearTimeout(entry.timer);
    if (data.error) {
      entry.reject(new Error(data.error));
    } else {
      entry.resolve(data.data);
    }
  };

  window.addEventListener('message', connect);
  // bfcache entries must not retain a previous document's capability.
  window.addEventListener('pagehide', close, { once: true });
  window.addEventListener('pageshow', (event) => {
    if (event.persisted && closed) {
      // The parent reloads this document instead of reusing a cached capability.
      window.parent.postMessage(
        { type: 'piped-plugin-restore', document: configuration.document, token: documentToken },
        configuration.origin,
      );
    }
  });
  window.PipedPlugin = Object.freeze({
    ready,
    async setDirty(dirty) {
      await ready;
      if (closed) {
        throw new Error('Plugin document closed.');
      }
      port.postMessage({ type: 'dirty', dirty: !!dirty });
    },
    async invoke(action, input = {}) {
      await ready;
      if (closed) {
        throw new Error('Plugin document closed.');
      }
      if (pending.size >= 4) {
        throw new Error('Too many pending plugin requests.');
      }
      return new Promise((resolve, reject) => {
        const id = ++sequence;
        const timer = window.setTimeout(() => {
          pending.delete(id);
          reject(new Error('Plugin request timed out.'));
        }, 10000);
        pending.set(id, { resolve, reject, timer });
        try {
          port.postMessage({ id, action, input });
        } catch (error) {
          pending.delete(id);
          window.clearTimeout(timer);
          reject(error);
        }
      });
    },
  });
})();
