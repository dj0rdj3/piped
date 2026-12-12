import {
  createApp,
  defineComponent,
  h,
  onBeforeUnmount,
  ref,
  withDirectives,
  type FunctionDirective,
  type PropType,
  type VNodeChild,
} from 'vue';
import { RemoteReceiver, type RemoteReceiverNode } from '@remote-dom/core/receivers';
import type { RemoteMutationRecord, RemoteNodeSerialization } from '@remote-dom/core';
import {
  boundedViewPacket,
  presentationAttributes,
  presentationElement,
  remoteEvents,
} from './remote-view-policy.ts';

// Reconcile after option updates. A selectedIndex prop would reset to zero
// when Vue removes it on a change to multiple selection.
const synchronizeSelection: FunctionDirective<HTMLSelectElement, unknown> = (element, binding) => {
  if (!element.multiple && typeof binding.value === 'string') {
    element.selectedIndex = Array.from(element.options).findLastIndex((option) =>
      option.hasAttribute('selected'),
    );
  }
};

export function createPluginRenderer(root: HTMLElement, send: (packet: unknown) => void) {
  const receiver = new RemoteReceiver();
  const revision = ref(0);
  let closed = false;

  const RemoteNode = defineComponent({
    props: { node: { type: Object as PropType<RemoteReceiverNode>, required: true } },
    setup(props) {
      const changed = ref(0);
      const lifetime = new AbortController();
      receiver.subscribe(props.node, () => changed.value++, { signal: lifetime.signal });
      onBeforeUnmount(() => lifetime.abort());
      return () => {
        void changed.value;
        return render(props.node);
      };
    },
  });

  function render(node: RemoteReceiverNode): VNodeChild {
    if (node.type === 3) {
      return node.data;
    }
    if (node.type !== 1 || !presentationElement(node.element)) {
      return null;
    }
    const props: Record<string, unknown> = presentationAttributes(node.element, {
      ...node.attributes,
      ...node.properties,
    });
    props.key = node.id;
    const selection = props['data-piped-selection-set'];
    for (const type of remoteEvents) {
      props[`on${type[0].toUpperCase()}${type.slice(1)}`] = (event: Event) => {
        if (type === 'submit') {
          event.preventDefault();
        }
        const target = event.target as HTMLInputElement;
        const keyboard = event as KeyboardEvent;
        send({
          type: 'event',
          event: type,
          node: target.getAttribute('data-piped-node'),
          value: typeof target.value === 'string' ? target.value.slice(0, 65536) : '',
          checked: target.checked === true,
          ...(target instanceof HTMLSelectElement
            ? {
                selectedIndices: Array.from(target.options)
                  .map((option, index) => (option.selected ? index : -1))
                  .filter((index) => index >= 0),
              }
            : {}),
          key: keyboard.key?.slice(0, 64),
          ctrlKey: keyboard.ctrlKey === true,
          altKey: keyboard.altKey === true,
          shiftKey: keyboard.shiftKey === true,
          metaKey: keyboard.metaKey === true,
        });
        // One native event is dispatched through the virtual DOM, where it
        // bubbles normally. Do not send it again for every rendered ancestor.
        event.stopPropagation();
      };
    }
    const rendered = h(
      node.element,
      props,
      node.children.map((child) => h(RemoteNode, { node: child, key: child.id })),
    );
    return node.element === 'select'
      ? withDirectives(rendered, [[synchronizeSelection, selection]])
      : rendered;
  }

  const app = createApp(() => {
    void revision.value;
    return receiver.root.children.map((node) => h(RemoteNode, { node, key: node.id }));
  });
  app.mount(root);

  function validateNode(node: RemoteNodeSerialization, ids: Set<string>, depth = 0) {
    if (
      depth > 48 ||
      ids.size >= 8192 ||
      typeof node.id !== 'string' ||
      node.id.length > 64 ||
      node.id === '~' ||
      ![1, 3, 8].includes(node.type) ||
      ids.has(node.id) ||
      receiver.get(node)
    ) {
      throw new Error('Invalid plugin rendering tree.');
    }
    ids.add(node.id);
    if (node.type === 1) {
      if (
        !Array.isArray(node.children) ||
        (node.eventListeners && Object.keys(node.eventListeners).length)
      ) {
        throw new Error('Invalid plugin rendering tree.');
      }
      for (const child of node.children) {
        validateNode(child, ids, depth + 1);
      }
    } else if (typeof node.data !== 'string') {
      throw new Error('Plugin text must be a string.');
    }
  }

  return {
    mutate(records: RemoteMutationRecord[]) {
      if (!boundedViewPacket(records) || !Array.isArray(records) || records.length > 8192) {
        throw new Error('Plugin rendering limit exceeded.');
      }
      for (const record of records) {
        if (
          !Array.isArray(record) ||
          record.length < 3 ||
          typeof record[1] !== 'string' ||
          ![0, 1, 2, 3].includes(record[0])
        ) {
          throw new Error('Invalid plugin rendering operation.');
        }
        if (record[0] === 0) {
          validateNode(record[2], new Set());
        } else if (record[0] === 2 && typeof record[2] !== 'string') {
          throw new Error('Plugin text must be a string.');
        } else if (record[0] === 3 && record[4] === 3) {
          throw new Error('Executable plugin properties are forbidden.');
        }
        receiver.connection.mutate([record]);
      }
      // Bound the accumulated tree as well as individual packets.
      const pending = receiver.root.children.map((node) => ({ node, depth: 0 }));
      let count = 0;
      while (pending.length) {
        const { node, depth } = pending.pop()!;
        if (++count > 8192 || depth > 48) {
          throw new Error('Plugin rendering limit exceeded.');
        }
        if (node.type === 1) {
          pending.push(...node.children.map((child) => ({ node: child, depth: depth + 1 })));
        }
      }
      if (!boundedViewPacket(receiver.root)) {
        throw new Error('Plugin rendering limit exceeded.');
      }
      revision.value++;
    },
    close() {
      if (!closed) {
        closed = true;
        app.unmount();
      }
    },
  };
}
