import * as Vue from 'vue';
import { onTestFinished, vi } from 'vitest';
import { AssertionError, fail } from 'node:assert';

const requestMock = vi.fn();
vi.doMock('../../src/lib/api.ts', () => ({ api: requestMock }));
const components = import.meta.glob('../../src/**/*.vue');

// Components legitimately catch API failures. A broken test fixture is not an
// API failure: retain assertion errors so that catch blocks cannot hide them.
function checkedRequest(request) {
  const failures = [];
  onTestFinished(() => {
    if (failures.length) {
      throw failures[0];
    }
  });
  const record = (error) => {
    if (error instanceof AssertionError || error?.code === 'PIPED_TEST_FIXTURE') {
      failures.push(error);
    }
    throw error;
  };
  return (...args) => {
    try {
      if (!request) {
        fail('Unexpected API call in a fixture without a request handler.');
      }
      return Promise.resolve(request(...args)).catch(record);
    } catch (error) {
      return record(error);
    }
  };
}

// Load the real Vite-compiled component so coverage maps to its original SFC.
export async function mountComponent(
  filename,
  { props = {}, request, browser = {}, globals = {}, prepare } = {},
) {
  vi.stubGlobal('window', Object.create(globalThis, Object.getOwnPropertyDescriptors(browser)));
  for (const [name, value] of Object.entries(globals)) {
    if (name === 'document') {
      for (const [property, setting] of Object.entries(value)) {
        vi.spyOn(document, property, 'get').mockReturnValue(setting);
      }
    } else {
      vi.stubGlobal(name, value);
    }
  }
  const component = await loadComponent(filename, request);
  return mountDefinition(component, { props, prepare });
}

export async function loadComponent(filename, request) {
  requestMock.mockImplementation(checkedRequest(request));
  const load = components['../../src/' + filename];
  if (!load) {
    throw new Error('Unknown component fixture: ' + filename);
  }
  return (await load()).default;
}

// Mount real compiled templates and child components into the test document.
export async function mountView(filename, { props = {}, request, slots = {}, provide = {} } = {}) {
  const component = await loadComponent(filename, request);
  const values = Vue.reactive({ ...props });
  const instance = Vue.ref(null);
  const events = [];
  const listeners = Object.fromEntries(
    (component.emits || []).map((name) => [
      'on' + name.replace(/(^|-)([a-z])/g, (_match, _separator, letter) => letter.toUpperCase()),
      (...args) => events.push([name, ...args]),
    ]),
  );
  const element = document.createElement('div');
  document.body.append(element);
  const app = Vue.createApp({
    render: () => Vue.h(component, { ...values, ...listeners, ref: instance }, slots),
  });
  for (const [key, value] of Object.entries(provide)) {
    app.provide(key, value);
  }
  app.mount(element);
  let mounted = true;
  const unmount = () => {
    if (mounted) {
      mounted = false;
      app.unmount();
      element.remove();
    }
  };
  onTestFinished(unmount);
  await settle();
  return {
    element,
    events,
    instance,
    unmount,
    async setProps(next) {
      Object.assign(values, next);
      await settle();
    },
  };
}

export function mountModel(factory, { props = {}, request, browser = {}, prepare } = {}) {
  const events = [];
  const checked = checkedRequest(request);
  const component = {
    setup() {
      return factory(
        props,
        (...args) => events.push(args),
        checked,
        Object.create(globalThis, Object.getOwnPropertyDescriptors(browser)),
      );
    },
  };
  return { ...mountDefinition(component, { props, prepare }), events };
}

function mountDefinition(component, { props, prepare }) {
  const events = [];
  const listeners = Object.fromEntries(
    (component.emits ?? []).map((name) => [
      'on' + name.replace(/(^|-)([a-z])/g, (_match, _separator, letter) => letter.toUpperCase()),
      (...args) => events.push([name, ...args]),
    ]),
  );
  let state;
  const renderer = Vue.createRenderer({
    createComment: () => ({}),
    insert() {},
    remove() {},
    parentNode: () => null,
    nextSibling: () => null,
  });
  const app = renderer.createApp(
    {
      ...component,
      setup(props, context) {
        state = component.setup(props, context);
        prepare?.(state);
        return state;
      },
      render: () => null,
    },
    { ...props, ...listeners },
  );
  app.mount({});
  return { state: Vue.proxyRefs(state), events, unmount: () => app.unmount() };
}

export function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((done, fail) => {
    resolve = done;
    reject = fail;
  });
  return { promise, resolve, reject };
}

export async function settle() {
  for (let tick = 0; tick < 12; tick++) {
    await Promise.resolve();
  }
  await Vue.nextTick();
}
