// Trusted test automation in the actual renderer. Package code cannot access
// this browser document or forge these rendered-state checks from its worker.
(() => {
  let clicked = false;
  let selectionMode = 0;
  const timer = window.setInterval(async () => {
    try {
      if (document.getElementById('result')?.textContent !== 'Probe complete') {
        return;
      }
      const button = document.getElementById('vue-button');
      if (!button) {
        return;
      }
      if (!clicked) {
        if (
          document.getElementById('initial-notes').value !== 'Saved notes' ||
          document.getElementById('deselected-choice').selectedIndex !== -1 ||
          document.getElementById('initial-choice').value !== 'second' ||
          document.getElementById('initial-checkbox').value !== 'on'
        ) {
          throw new Error('Native form defaults changed during remote rendering.');
        }
        const single = document.getElementById('vue-single');
        const multiple = document.getElementById('vue-multiple');
        if (
          single.value !== 'b' ||
          document.getElementById('vue-cleared').selectedIndex !== -1 ||
          JSON.stringify(Array.from(multiple.selectedOptions, (option) => option.value)) !==
            '["a","c"]'
        ) {
          throw new Error('Vue select models did not initialize the native controls.');
        }
        if (document.querySelector('iframe,script:not([nonce]),[srcdoc],[href^="http"],[action]')) {
          throw new Error(
            'Package markup reached an executable or network-bearing browser element.',
          );
        }
        clicked = true;
        const input = document.getElementById('custom-draft');
        input.value = 'edited draft';
        input.dispatchEvent(new window.Event('input', { bubbles: true }));
        single.selectedIndex = 2;
        single.dispatchEvent(new window.Event('change', { bubbles: true }));
        Array.from(multiple.options).forEach((option, index) => (option.selected = index > 0));
        multiple.dispatchEvent(new window.Event('change', { bubbles: true }));
        document.getElementById('classic').click();
        document.getElementById('escape-link').click();
        button.click();
      }
      if (document.getElementById('interaction-result')?.textContent !== 'complete') {
        return;
      }
      if (
        button.textContent !== 'Count 1' ||
        document.getElementById('classic-result')?.textContent !== 'classic:edited draft'
      ) {
        throw new Error(
          'Remote DOM did not preserve native events, script globals and Vue rendering.',
        );
      }
      const selections = JSON.parse(
        document.getElementById('interaction-result').getAttribute('data-selections'),
      );
      if (selections.single !== 'c' || JSON.stringify(selections.multiple) !== '["b","c"]') {
        throw new Error('Native select changes did not reach the Vue models.');
      }
      const modeChoice = document.getElementById('mode-choice');
      if (selectionMode === 0) {
        if (modeChoice.value !== 'b') {
          throw new Error('The initial mode-changing select lost its value.');
        }
        selectionMode = 1;
        document.getElementById('mode-toggle').click();
        return;
      }
      if (selectionMode === 1) {
        if (!modeChoice.multiple) {
          return;
        }
        if (
          JSON.stringify(Array.from(modeChoice.selectedOptions, (option) => option.value)) !==
            '["b"]' ||
          document.getElementById('mode-state').textContent !== '["b"]'
        ) {
          throw new Error('Changing to multiple selection reset the native choice.');
        }
        Array.from(modeChoice.options).forEach(
          (option) => (option.selected = option.value !== 'b'),
        );
        modeChoice.dispatchEvent(new window.Event('change', { bubbles: true }));
        selectionMode = 2;
        document.getElementById('mode-toggle').click();
        return;
      }
      if (selectionMode === 2) {
        if (modeChoice.multiple) {
          return;
        }
        if (
          modeChoice.value !== 'c' ||
          document.getElementById('mode-state').textContent !== '["c"]'
        ) {
          throw new Error('Changing to single selection applied a stale option index.');
        }
        selectionMode = 3;
        document.getElementById('mode-toggle').click();
        return;
      }
      if (!modeChoice.multiple) {
        return;
      }
      if (
        JSON.stringify(Array.from(modeChoice.selectedOptions, (option) => option.value)) !==
          '["c"]' ||
        document.getElementById('mode-state').textContent !== '["c"]'
      ) {
        throw new Error('A repeated mode change revived stale selections.');
      }
      window.clearInterval(timer);
      await window.PipedPlugin.invoke('echo', {
        rendered: {
          vue: button.textContent,
          classic: document.getElementById('classic-result').textContent,
          selections,
        },
      });
    } catch (error) {
      window.clearInterval(timer);
      await window.PipedPlugin.invoke('echo', { renderedError: error.message });
    }
  }, 50);
  window.addEventListener('pagehide', () => window.clearInterval(timer), { once: true });
})();
