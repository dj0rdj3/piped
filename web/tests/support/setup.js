import { afterEach, beforeEach, vi } from 'vitest';

const browser = globalThis.window;
const page = globalThis.document;

beforeEach(() => {
  if (browser) {
    globalThis.window = browser;
    browser.history.replaceState(null, '', '/');
    browser.localStorage.clear();
  }
});

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
  if (browser) {
    globalThis.window = browser;
    page.body.replaceChildren();
  }
});

// jsdom does not implement the dialog top layer; native behavior remains covered
// by browser checks. Unit tests still dispatch and assert cancellation events.
if (globalThis.HTMLDialogElement) {
  Object.defineProperty(HTMLDialogElement.prototype, 'showModal', {
    configurable: true,
    value() {
      this.open = true;
    },
  });
}
