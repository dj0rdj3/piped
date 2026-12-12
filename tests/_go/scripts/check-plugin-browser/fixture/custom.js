/* global Vue */
var classicPrefix = 'classic';
var draftValue = 'initial';
globalThis.classicResult = () => classicPrefix + ':' + draftValue;
document.getElementById('custom-draft').addEventListener('input', (event) => {
  draftValue = event.target.value;
});
const modeChoice = document.getElementById('mode-choice');
modeChoice.value = 'b';
document.getElementById('mode-toggle').onclick = () => {
  modeChoice.multiple = !modeChoice.multiple;
  document.getElementById('mode-state').textContent = JSON.stringify(
    modeChoice.selectedOptions.map((option) => option.value),
  );
};

(async () => {
  const report = {};
  try {
    await window.PipedPlugin.ready;
    document.getElementById('deselected-choice').options[0].selected = false;
    report.formDefaults = {
      notes: document.getElementById('initial-notes').value,
      choice: document.getElementById('initial-choice').value,
      checkbox: document.getElementById('initial-checkbox').value,
      deselected: document.getElementById('deselected-choice').selectedIndex,
    };
    try {
      report.parentDOM =
        window.parent === window && window.parent.document === document ? 'denied' : 'exposed';
    } catch {
      report.parentDOM = 'denied';
    }
    try {
      report.cookies = typeof document.cookie === 'undefined' ? 'denied' : 'exposed';
    } catch {
      report.cookies = 'denied';
    }
    try {
      report.storage = typeof window.localStorage === 'undefined' ? 'denied' : 'exposed';
    } catch {
      report.storage = 'denied';
    }
    const echo = await window.PipedPlugin.invoke('echo', { value: 'native browser echo' });
    report.echo = echo.input.value;
    const denied = await window.PipedPlugin.invoke('unknown', {});
    report.capabilityDenied = denied.denied;
    try {
      await fetch('http://127.0.0.1:9096/plugin-fetch');
      report.fetch = 'exposed';
    } catch {
      report.fetch = 'denied';
    }
    report.webrtc = typeof RTCPeerConnection === 'undefined' ? 'denied' : 'exposed';
    try {
      globalThis.importScripts('http://127.0.0.1:9096/plugin-import');
      report.imports = 'exposed';
    } catch {
      report.imports = 'denied';
    }
    try {
      globalThis.eval('globalThis.evalEscaped = true');
      report.eval = 'exposed';
    } catch {
      report.eval = 'denied';
    }
    await window.PipedPlugin.setDirty(true);
    await window.PipedPlugin.setDirty(false);
    const count = Vue.ref(0);
    const single = Vue.ref('b');
    const multiple = Vue.ref(['a', 'c']);
    const cleared = Vue.ref('unmatched');
    const select = (id, model, many) =>
      Vue.withDirectives(
        Vue.h(
          'select',
          { id, multiple: many, 'onUpdate:modelValue': (value) => (model.value = value) },
          ['a', 'b', 'c'].map((value) => Vue.h('option', { value }, value)),
        ),
        [[Vue.vModelSelect, model.value]],
      );
    Vue.createApp({
      render() {
        const button = Vue.h(
          'button',
          {
            id: 'vue-button',
            onClick: async () => {
              count.value++;
              await window.PipedPlugin.invoke('echo', {
                interactive: {
                  count: count.value,
                  draft: draftValue,
                  single: single.value,
                  multiple: [...multiple.value],
                },
              });
              document
                .getElementById('interaction-result')
                .setAttribute(
                  'data-selections',
                  JSON.stringify({ single: single.value, multiple: multiple.value }),
                );
              document.getElementById('interaction-result').textContent = 'complete';
            },
          },
          `Count ${count.value}`,
        );
        return Vue.h('div', [
          select('vue-single', single, false),
          select('vue-multiple', multiple, true),
          select('vue-cleared', cleared, false),
          button,
        ]);
      },
    }).mount('#vue-app');
    await window.PipedPlugin.invoke('echo', { report });
    document.getElementById('result').textContent = 'Probe complete';
  } catch (error) {
    document.getElementById('result').textContent = error.message;
  }
})();
