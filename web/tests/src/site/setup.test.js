import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import path from 'node:path';
import { afterEach, beforeEach, expect, test, vi } from 'vitest';
import { initializeSetupTabs } from '../../../site/setup.js';

const source = readFileSync(
  path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../../../site/docs/index.html'),
  'utf8',
);
let dispose;

beforeEach(() => {
  const page = new window.DOMParser().parseFromString(source, 'text/html');
  document.body.innerHTML = page.querySelector('main').outerHTML;
  window.Element.prototype.scrollIntoView = vi.fn();
});

afterEach(() => {
  dispose?.();
  dispose = undefined;
  delete window.Element.prototype.scrollIntoView;
});

function initialize() {
  dispose = initializeSetupTabs(document, window);
}

function expectMethod(method) {
  const binary = document.getElementById('setup-binary');
  const docker = document.getElementById('docker');
  expect(binary.hidden).toBe(method !== 'binary');
  expect(docker.hidden).toBe(method !== 'docker');
  for (const [name, panel] of [
    ['binary', binary],
    ['docker', docker],
  ]) {
    const tab = document.getElementById('setup-tab-' + name);
    expect(tab.getAttribute('aria-selected')).toBe(String(method === name));
    expect(tab.tabIndex).toBe(method === name ? 0 : -1);
    expect(panel.getAttribute('role')).toBe('tabpanel');
    expect(panel.getAttribute('aria-labelledby')).toBe(tab.id);
    expect(panel.tabIndex).toBe(0);
  }
  for (const link of document.querySelectorAll('[data-setup-for]')) {
    expect(link.hidden, link.textContent).toBe(link.dataset.setupFor !== method);
  }
  expect(document.getElementById('https').hidden).toBe(false);
  expect(document.getElementById('backups').hidden).toBe(false);
}

test('setup defaults to Binary and clicking either tab changes the visible guide and bookmark', () => {
  initialize();
  expect(document.querySelector('[data-setup-tabs]').hidden).toBe(false);
  expectMethod('binary');
  document.getElementById('setup-tab-docker').click();
  expectMethod('docker');
  expect(window.location.hash).toBe('#docker');
  document.getElementById('setup-tab-binary').click();
  expectMethod('binary');
  expect(window.location.hash).toBe('#setup-binary');
});

test.each([
  ['binary', 'ArrowRight', 'docker'],
  ['docker', 'ArrowRight', 'binary'],
  ['binary', 'ArrowLeft', 'docker'],
  ['docker', 'ArrowLeft', 'binary'],
  ['docker', 'Home', 'binary'],
  ['binary', 'End', 'docker'],
])('keyboard navigation from %s with %s selects and focuses %s', (from, key, to) => {
  initialize();
  const tab = document.getElementById('setup-tab-' + from);
  tab.click();
  tab.focus();
  const event = new KeyboardEvent('keydown', { key, cancelable: true });
  tab.dispatchEvent(event);
  expect(event.defaultPrevented).toBe(true);
  expectMethod(to);
  expect(document.activeElement.id).toBe('setup-tab-' + to);
});

test('other keys preserve native button activation and page scrolling', () => {
  initialize();
  const tab = document.getElementById('setup-tab-binary');
  for (const key of ['ArrowDown', 'ArrowUp', 'Tab', 'Enter', ' ']) {
    const event = new KeyboardEvent('keydown', { key, cancelable: true });
    tab.dispatchEvent(event);
    expect(event.defaultPrevented).toBe(false);
    expectMethod('binary');
  }
});

test('deep links reveal the correct panel on load and when the fragment changes', () => {
  window.history.replaceState(null, '', '#docker-init');
  initialize();
  expectMethod('docker');
  expect(window.Element.prototype.scrollIntoView).toHaveBeenLastCalledWith();
  expect(window.Element.prototype.scrollIntoView.mock.instances.at(-1).id).toBe('docker-init');
  window.history.replaceState(null, '', '#initialize');
  window.dispatchEvent(new window.HashChangeEvent('hashchange'));
  expectMethod('binary');
  expect(window.Element.prototype.scrollIntoView.mock.instances.at(-1).id).toBe('initialize');
  document.getElementById('setup-tab-docker').click();
  for (const fragment of ['#https', '#unknown', '#%3Cscript%3E', '']) {
    window.history.replaceState(null, '', '/piped/docs/' + fragment);
    window.dispatchEvent(new window.HashChangeEvent('hashchange'));
    expectMethod('docker');
  }
});

test('disposing removes fragment listeners', () => {
  initialize();
  dispose();
  window.history.replaceState(null, '', '#docker');
  window.dispatchEvent(new window.HashChangeEvent('hashchange'));
  expectMethod('binary');
});

test.each(['missing list', 'empty list', 'missing panel'])(
  'incomplete markup leaves instructions readable: %s',
  (scenario) => {
    const list = document.querySelector('[data-setup-tabs]');
    if (scenario === 'missing list') {
      list.remove();
    } else if (scenario === 'empty list') {
      list.replaceChildren();
    } else {
      document.getElementById('setup-tab-docker').setAttribute('aria-controls', 'missing');
    }
    initialize();
    expect(document.getElementById('setup-binary').hidden).toBe(false);
    expect(document.getElementById('docker').hidden).toBe(false);
    expect(list.hidden).toBe(true);
  },
);

test('module startup enhances the actual document', async () => {
  const events = vi.spyOn(window, 'addEventListener');
  vi.resetModules();
  await import('../../../site/setup.js');
  expectMethod('binary');
  const listener = events.mock.calls.find(([name]) => name === 'hashchange')[1];
  window.removeEventListener('hashchange', listener);
});
