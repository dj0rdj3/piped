import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import path from 'node:path';
import { afterEach, beforeEach, expect, test, vi } from 'vitest';
import { initializeContents } from '../../../site/contents.js';
import { initializeSetupTabs } from '../../../site/setup.js';

const browser = window;
let view;
let frames;
let observers;
let positions;
let dispose;

beforeEach(() => {
  document.body.innerHTML = `
    <article>
      <section id="intro"><h2>Introduction</h2></section>
      <section id="details"><h2>Details</h2></section>
      <section id="final"><h2>Final steps</h2></section>
    </article>
    <nav aria-label="On this page">
      <a href="#intro">Introduction</a>
      <a href="#details">Details</a>
      <a href="#missing">Missing target</a>
      <a href="/another-page/">Another page</a>
      <a href="#final">Final steps</a>
    </nav>
  `;
  frames = new Map();
  observers = [];
  positions = { intro: 400, details: 1400, final: 4700 };
  let nextFrame = 0;
  view = Object.assign(new browser.EventTarget(), {
    innerHeight: 1000,
    scrollY: 0,
    history: browser.history,
    location: browser.location,
    requestAnimationFrame: vi.fn((callback) => {
      const id = nextFrame++;
      frames.set(id, callback);
      return id;
    }),
    cancelAnimationFrame: vi.fn((id) => frames.delete(id)),
    MutationObserver: class extends browser.MutationObserver {
      constructor(callback) {
        super(callback);
        observers.push(this);
      }
    },
  });
  vi.spyOn(document.documentElement, 'scrollHeight', 'get').mockReturnValue(5000);
  for (const section of document.querySelectorAll('article section')) {
    measure(section);
  }
});

afterEach(() => {
  dispose?.();
  dispose = undefined;
  for (const observer of observers) {
    observer.disconnect();
  }
  frames.clear();
});

function measure(section) {
  vi.spyOn(section, 'getBoundingClientRect').mockImplementation(
    () => new browser.DOMRect(0, positions[section.id] - view.scrollY, 600, 300),
  );
}

function initialize() {
  dispose = initializeContents(document, view);
}

function flushFrame() {
  const callbacks = [...frames.values()];
  frames.clear();
  for (const callback of callbacks) {
    callback(0);
  }
}

function expectCurrent(fragment) {
  const links = [...document.querySelectorAll('nav[aria-label="On this page"] a[aria-current]')];
  expect(links.map((link) => link.getAttribute('href'))).toEqual(fragment ? [fragment] : []);
  for (const link of links) {
    expect(link.getAttribute('aria-current')).toBe('location');
  }
}

test('initial highlighting preserves native links, browser history and keyboard focus', () => {
  const link = document.querySelector('a[href="#details"]');
  link.focus();
  browser.history.replaceState(null, '', '#intro');
  const historyLength = browser.history.length;
  initialize();
  expectCurrent('#intro');
  expect(document.activeElement).toBe(link);
  expect(browser.location.hash).toBe('#intro');
  expect(browser.history.length).toBe(historyLength);
  expect(link.getAttribute('href')).toBe('#details');
  expect(view.scrollY).toBe(0);
});

test('scrolling follows the top quarter of the viewport in both directions and coalesces events', () => {
  initialize();
  view.scrollY = 1149;
  view.dispatchEvent(new browser.Event('scroll'));
  view.dispatchEvent(new browser.Event('scroll'));
  expect(view.requestAnimationFrame).toHaveBeenCalledTimes(1);
  expect(frames.size).toBe(1);
  flushFrame();
  expectCurrent('#intro');
  view.scrollY = 1150;
  view.dispatchEvent(new browser.Event('scroll'));
  flushFrame();
  expectCurrent('#details');
  view.scrollY = 500;
  view.dispatchEvent(new browser.Event('scroll'));
  flushFrame();
  expectCurrent('#intro');
});

test('deep links, page load and resizing recompute the visible section without rewriting the URL', () => {
  browser.history.replaceState(null, '', '#details');
  view.scrollY = 1200;
  initialize();
  expectCurrent('#details');
  view.scrollY = 1100;
  view.dispatchEvent(new browser.Event('hashchange'));
  flushFrame();
  expectCurrent('#intro');
  view.innerHeight = 1600;
  view.dispatchEvent(new browser.Event('resize'));
  flushFrame();
  expectCurrent('#details');
  view.scrollY = 0;
  view.dispatchEvent(new browser.Event('load'));
  flushFrame();
  expectCurrent('#intro');
  expect(browser.location.hash).toBe('#details');
});

test('the short final section becomes current at the page bottom, but a short page starts at its first section', () => {
  initialize();
  view.scrollY = 3998;
  view.dispatchEvent(new browser.Event('scroll'));
  flushFrame();
  expectCurrent('#details');
  view.scrollY = 3999;
  view.dispatchEvent(new browser.Event('scroll'));
  flushFrame();
  expectCurrent('#final');
  positions = { intro: 100, details: 400, final: 700 };
  view.scrollY = 0;
  vi.spyOn(document.documentElement, 'scrollHeight', 'get').mockReturnValue(900);
  view.dispatchEvent(new browser.Event('resize'));
  flushFrame();
  expectCurrent('#intro');
});

test('nested sections take over from their parent when they reach the reading position', () => {
  document
    .getElementById('details')
    .insertAdjacentHTML('beforeend', '<div id="nested">Nested</div>');
  document
    .querySelector('a[href="#final"]')
    .insertAdjacentHTML('beforebegin', '<a href="#nested">Nested details</a>');
  positions.nested = 1900;
  measure(document.getElementById('nested'));
  initialize();
  view.scrollY = 1300;
  view.dispatchEvent(new browser.Event('scroll'));
  flushFrame();
  expectCurrent('#details');
  view.scrollY = 1700;
  view.dispatchEvent(new browser.Event('scroll'));
  flushFrame();
  expectCurrent('#nested');
});

test('hidden links and hidden content cannot stay current, and visibility changes are observed', async () => {
  view.scrollY = 1200;
  initialize();
  expectCurrent('#details');
  document.querySelector('a[href="#details"]').hidden = true;
  await Promise.resolve();
  flushFrame();
  expectCurrent('#intro');
  document.querySelector('a[href="#details"]').hidden = false;
  document.getElementById('details').hidden = true;
  await Promise.resolve();
  flushFrame();
  expectCurrent('#intro');
  document.querySelector('article').hidden = true;
  await Promise.resolve();
  flushFrame();
  expectCurrent(undefined);
});

test('the actual installation tabs keep highlighting within the selected guide', async () => {
  const source = readFileSync(
    path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../../../site/docs/index.html'),
    'utf8',
  );
  const page = new browser.DOMParser().parseFromString(source, 'text/html');
  document.body.innerHTML = page.querySelector('main').outerHTML;
  for (const link of document.querySelectorAll('nav[aria-label="On this page"] a')) {
    const target = document.getElementById(link.hash.slice(1));
    positions[target.id] = 2000;
    measure(target);
  }
  positions.install = 100;
  positions.docker = 80;
  const stopTabs = initializeSetupTabs(document, view);
  try {
    initialize();
    expectCurrent('#install');
    document.getElementById('setup-tab-docker').click();
    await Promise.resolve();
    flushFrame();
    expectCurrent('#docker');
    document.getElementById('setup-tab-binary').click();
    await Promise.resolve();
    flushFrame();
    expectCurrent('#install');
  } finally {
    stopTabs();
  }
});

test.each(['missing navigation', 'no links', 'missing targets'])(
  'incomplete contents markup does not add listeners: %s',
  (scenario) => {
    const navigation = document.querySelector('nav');
    if (scenario === 'missing navigation') {
      navigation.remove();
    } else if (scenario === 'no links') {
      navigation.replaceChildren();
    } else {
      document.querySelector('article').remove();
    }
    initialize();
    view.dispatchEvent(new browser.Event('scroll'));
    expect(view.requestAnimationFrame).not.toHaveBeenCalled();
    expect(observers).toHaveLength(0);
  },
);

test.each([false, true])(
  'disposing cancels pending work and all event sources: pending=%s',
  async (pending) => {
    initialize();
    if (pending) {
      view.dispatchEvent(new browser.Event('scroll'));
    }
    dispose();
    expect(view.cancelAnimationFrame.mock.calls).toEqual(pending ? [[0]] : []);
    const calls = view.requestAnimationFrame.mock.calls.length;
    view.scrollY = 1500;
    for (const event of ['scroll', 'resize', 'hashchange', 'load']) {
      view.dispatchEvent(new browser.Event(event));
    }
    document.getElementById('details').hidden = true;
    await Promise.resolve();
    flushFrame();
    expectCurrent('#intro');
    expect(view.requestAnimationFrame).toHaveBeenCalledTimes(calls);
  },
);

test('module startup enhances the current document', async () => {
  vi.stubGlobal('window', view);
  vi.resetModules();
  await import('../../../site/contents.js');
  expectCurrent('#intro');
  view.scrollY = 1200;
  view.dispatchEvent(new browser.Event('scroll'));
  flushFrame();
  expectCurrent('#details');
});
