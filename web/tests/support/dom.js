import { vi } from 'vitest';
import { settle } from './component.js';

export function installTerminalLayout() {
  const observers = [];
  const measureText = vi.fn((text) => ({ width: text === '\u754c' ? 16 : 8 }));
  vi.spyOn(HTMLCanvasElement.prototype, 'getContext').mockReturnValue({ measureText, font: '' });
  vi.spyOn(HTMLElement.prototype, 'clientWidth', 'get').mockReturnValue(824);
  vi.spyOn(HTMLElement.prototype, 'clientHeight', 'get').mockReturnValue(320);
  vi.stubGlobal(
    'ResizeObserver',
    class {
      constructor(callback) {
        this.callback = callback;
        observers.push(this);
      }
      observe(element) {
        this.element = element;
      }
      disconnect() {
        this.disconnected = true;
      }
    },
  );
  return { observers, measureText };
}

export async function enter(element, value, event = 'input') {
  element.value = value;
  element.dispatchEvent(new Event(event, { bubbles: true }));
  await settle();
}

export async function click(element) {
  element.click();
  await settle();
}

export async function check(element, checked) {
  element.checked = checked;
  element.dispatchEvent(new Event('change', { bubbles: true }));
  await settle();
}

export async function submit(element) {
  element.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
  await settle();
}
