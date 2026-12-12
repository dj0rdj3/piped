import { Window } from '@remote-dom/polyfill';
import { remoteEvents } from './remote-view-policy.ts';

let nextNode = 0;

interface VirtualElement {
  localName: string;
  textContent: string | null;
  getAttribute(name: string): string | null;
  setAttribute(name: string, value: string): void;
  hasAttribute(name: string): boolean;
  removeAttribute(name: string): void;
  querySelectorAll(selector: string): Iterable<VirtualElement>;
  closest(selector: string): VirtualElement | null;
}

function selectedFormOptions(element: VirtualElement) {
  const options = [...element.querySelectorAll('option')];
  const selected = options.filter((option) => option.hasAttribute('selected'));
  if (element.hasAttribute('multiple')) {
    return selected;
  }
  if (selected.length) {
    return selected.slice(-1);
  }
  if (
    element.hasAttribute('data-piped-selection-set') ||
    Number(element.getAttribute('size')) > 1
  ) {
    return [];
  }
  const initial = options.find(
    (option) => !option.hasAttribute('disabled') && !option.closest('optgroup[disabled]'),
  );
  return initial ? [initial] : [];
}

export function setSelectSelection(element: VirtualElement, selectedIndices: number[]) {
  const selected = new Set(selectedIndices);
  const options = [...element.querySelectorAll('option')];
  options.forEach((option, index) => {
    if (selected.has(index)) {
      option.setAttribute('selected', '');
    } else {
      option.removeAttribute('selected');
    }
  });
  element.setAttribute(
    'data-piped-selection-set',
    String(options.findIndex((_option, index) => selected.has(index))),
  );
}

function formValue(element: VirtualElement): string {
  if (element.localName === 'select') {
    const selected = selectedFormOptions(element)[0];
    return selected ? formValue(selected) : '';
  }
  const explicit = element.getAttribute('value');
  if (explicit !== null) {
    return explicit;
  }
  if (element.localName === 'textarea') {
    return element.textContent || '';
  }
  if (element.localName === 'option') {
    return (element.textContent || '')
      .replace(/^[\t\n\f\r ]+|[\t\n\f\r ]+$/g, '')
      .replace(/[\t\n\f\r ]+/g, ' ');
  }
  return ['checkbox', 'radio'].includes(element.getAttribute('type') || '') ? 'on' : '';
}

function styleFor(element: VirtualElement) {
  const declarations = () =>
    new Map(
      (element.getAttribute('style') || '').split(';').flatMap((entry) => {
        const separator = entry.indexOf(':');
        return separator < 0
          ? []
          : [[entry.slice(0, separator).trim(), entry.slice(separator + 1).trim()]];
      }),
    );
  const propertyName = (name: string) =>
    name.replace(/[A-Z]/g, (letter) => `-${letter.toLowerCase()}`);
  const setProperty = (name: string, value: string) => {
    if (!/^(?:--[A-Za-z0-9-]+|[a-z][a-z0-9-]*)$/.test(name)) {
      return;
    }
    const values = declarations();
    values.set(name, String(value));
    element.setAttribute('style', [...values].map(([key, entry]) => `${key}:${entry}`).join(';'));
  };
  return new Proxy(Object.create(null), {
    has: () => true,
    get(_target, name) {
      if (name === 'cssText') {
        return element.getAttribute('style') || '';
      }
      if (name === 'setProperty') {
        return setProperty;
      }
      if (name === 'getPropertyValue') {
        return (key: string) => declarations().get(key) || '';
      }
      if (name === 'removeProperty') {
        return (key: string) => setProperty(key, '');
      }
      return typeof name === 'string' ? declarations().get(propertyName(name)) || '' : undefined;
    },
    set(_target, name, value) {
      if (name === 'cssText') {
        element.setAttribute('style', String(value));
      } else if (typeof name === 'string') {
        setProperty(propertyName(name), value);
      }
      return true;
    },
  });
}

function initializeElement(element: VirtualElement) {
  element.setAttribute('data-piped-node', String(++nextNode));
  Object.defineProperty(element, 'style', { value: styleFor(element) });
  if (element.localName === 'select') {
    Object.defineProperties(element, {
      options: { get: () => [...element.querySelectorAll('option')] },
      selectedOptions: { get: () => selectedFormOptions(element) },
      selectedIndex: {
        get: () => {
          const selected = selectedFormOptions(element)[0];
          return selected ? [...element.querySelectorAll('option')].indexOf(selected) : -1;
        },
        set: (value: number) => setSelectSelection(element, [value]),
      },
    });
  }
  for (const type of remoteEvents) {
    let listener: EventListener | null = null;
    Object.defineProperty(element, `on${type}`, {
      get: () => listener,
      set: (value: unknown) => {
        const target = element as unknown as EventTarget;
        if (listener) {
          target.removeEventListener(type, listener);
        }
        listener = typeof value === 'function' ? (value as EventListener) : null;
        if (listener) {
          target.addEventListener(type, listener);
        }
      },
    });
  }
  for (const name of [
    'value',
    'checked',
    'selected',
    'disabled',
    'required',
    'multiple',
    'readOnly',
  ]) {
    const attribute = name.toLowerCase();
    Object.defineProperty(element, name, {
      get: () => {
        if (name === 'value') {
          return formValue(element);
        }
        if (name === 'selected' && element.localName === 'option') {
          const select = element.closest('select');
          if (select) {
            return selectedFormOptions(select).includes(element);
          }
        }
        return element.hasAttribute(attribute);
      },
      set: (value: unknown) => {
        if (
          name === 'multiple' &&
          element.localName === 'select' &&
          element.hasAttribute('multiple') !== Boolean(value)
        ) {
          const options = [...element.querySelectorAll('option')];
          if (value) {
            const selected = selectedFormOptions(element);
            setSelectSelection(
              element,
              selected.map((option) => options.indexOf(option)),
            );
            element.setAttribute('multiple', '');
          } else {
            element.removeAttribute('multiple');
            element.removeAttribute('data-piped-selection-set');
            const selected = selectedFormOptions(element);
            setSelectSelection(
              element,
              selected.map((option) => options.indexOf(option)),
            );
          }
          return;
        }
        if (name === 'value' && element.localName === 'select') {
          const index = [...element.querySelectorAll('option')].findIndex(
            (option) => formValue(option) === String(value),
          );
          setSelectSelection(element, [index]);
          return;
        }
        if (name === 'selected' && element.localName === 'option') {
          const select = element.closest('select');
          if (select && !select.hasAttribute('multiple')) {
            if (value || selectedFormOptions(select).includes(element)) {
              const index = value ? [...select.querySelectorAll('option')].indexOf(element) : -1;
              setSelectSelection(select, [index]);
              return;
            }
          }
        }
        if (name !== 'value' && !value) {
          element.removeAttribute(attribute);
        } else {
          element.setAttribute(attribute, name === 'value' ? String(value) : '');
        }
      },
    });
  }
}

const ViewWindow = Window.with(() => ({
  createElement(element) {
    initializeElement(element);
  },
}));

// A separate module makes DOM initialization happen before importing classes
// from Remote DOM that extend HTMLElement or MutationObserver. This DOM is data
// inside the worker; it provides no access to the renderer's browser document.
export const workerWindow = new ViewWindow();
Window.setGlobal(workerWindow);
Object.assign(globalThis, {
  Event: workerWindow.Event,
  EventTarget: workerWindow.EventTarget,
  CustomEvent: workerWindow.CustomEvent,
});
initializeElement(workerWindow.document.documentElement);
initializeElement(workerWindow.document.head);
initializeElement(workerWindow.document.body);

Object.assign(workerWindow, {
  setTimeout: globalThis.setTimeout.bind(globalThis),
  clearTimeout: globalThis.clearTimeout.bind(globalThis),
  setInterval: globalThis.setInterval.bind(globalThis),
  clearInterval: globalThis.clearInterval.bind(globalThis),
  requestAnimationFrame: (callback: (time: number) => void) =>
    globalThis.setTimeout(() => callback(performance.now()), 16),
  cancelAnimationFrame: globalThis.clearTimeout.bind(globalThis),
});
