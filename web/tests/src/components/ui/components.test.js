import assert from 'node:assert/strict';
import { test, vi } from 'vitest';
import { h } from 'vue';
import { mountView, settle } from '../../../support/component.js';

function input(element, value) {
  element.value = value;
  element.dispatchEvent(new Event('input', { bubbles: true }));
}

for (const variant of ['primary', 'secondary', 'danger', 'icon', 'text']) {
  test(`buttons render the ${variant} variant with accessible disabled behavior`, async () => {
    const view = await mountView('components/ui/AppButton.vue', {
      props: { variant, danger: true, disabled: true },
      slots: { default: () => 'Action' },
    });
    const button = view.element.querySelector('button');
    assert.equal(button.type, 'button');
    assert.equal(button.textContent, 'Action');
    assert.equal(button.disabled, true);
    assert.match(button.className, /focus-visible/);
    await view.setProps({ disabled: false, danger: false, type: 'submit' });
    assert.equal(button.disabled, false);
    assert.equal(button.type, 'submit');
  });
}

test('form controls update their model and preserve native input attributes', async () => {
  const view = await mountView('components/ui/FormInput.vue', {
    props: { id: 'name', modelValue: 'initial', required: true, maxlength: 64 },
  });
  const field = view.element.querySelector('input');
  assert.equal(field.value, 'initial');
  assert.equal(field.required, true);
  assert.equal(field.maxLength, 64);
  input(field, 'changed');
  await settle();
  assert.deepEqual(view.events.at(-1), ['update:modelValue', 'changed']);
  await view.setProps({ multiline: true, modelValue: 'two\nlines' });
  const textarea = view.element.querySelector('textarea');
  assert.equal(textarea.value, 'two\nlines');
  input(textarea, 'updated');
  await settle();
  assert.deepEqual(view.events.at(-1), ['update:modelValue', 'updated']);
});

test('status messages expose appropriate roles and render slot content as text', async () => {
  const view = await mountView('components/ui/StatusMessage.vue', {
    slots: { default: () => '<script>text</script>', action: () => h('button', 'Retry') },
  });
  assert.ok(view.element.querySelector('[role="status"]'));
  assert.equal(view.element.querySelector('script'), null);
  assert.match(view.element.textContent, /<script>text<\/script>/);
  await view.setProps({ variant: 'error' });
  assert.ok(view.element.querySelector('[role="alert"]'));
  assert.equal(view.element.querySelector('button').textContent, 'Retry');
});

test('table loading and error states offer an explicit retry without extra actions', async () => {
  const view = await mountView('components/ui/TableLoadState.vue', { props: { loading: true } });
  assert.match(view.element.querySelector('[role="status"]').textContent, /Loading/);
  await view.setProps({ loading: false, error: 'Temporary failure' });
  assert.equal(view.element.querySelector('[role="alert"]').textContent, 'Temporary failure');
  view.element.querySelector('button').click();
  assert.deepEqual(view.events, [['retry']]);
  await view.setProps({ error: '' });
  assert.equal(view.element.querySelector('button'), null);
});

test('page headings retain their accessible title and open the navigation', async () => {
  const view = await mountView('components/ui/PageHeading.vue', {
    props: { title: 'Hosts', titleId: 'hosts-title' },
    slots: { default: () => 'Toolbar' },
  });
  assert.equal(view.element.querySelector('#hosts-title').textContent, 'Hosts');
  view.element.querySelector('button[aria-label="Open navigation"]').click();
  assert.deepEqual(view.events, [['open-navigation']]);
  assert.match(view.element.textContent, /Toolbar/);
});

test('secret editor keeps stored values write-only, adds bounded rows and removes by identity', async () => {
  const rows = [{ key: 5, name: 'TOKEN', value: '', stored: true }];
  const view = await mountView('components/ui/NamedSecretsEditor.vue', {
    props: { modelValue: rows, idPrefix: 'job', description: 'Encrypted values' },
  });
  assert.equal(view.element.querySelector('[aria-label="Secret 1 name"]').readOnly, true);
  const secret = view.element.querySelector('[aria-label="Secret 1 value"]');
  assert.equal(secret.type, 'password');
  assert.equal(secret.required, false);
  assert.equal(secret.placeholder, 'Leave empty to keep');
  [...view.element.querySelectorAll('button')]
    .find((button) => button.textContent.includes('Add secret'))
    .click();
  await settle();
  assert.equal(rows.length, 2);
  assert.equal(view.element.querySelector('[aria-label="Secret 2 name"]').readOnly, false);
  assert.equal(view.element.querySelector('[aria-label="Secret 2 value"]').required, true);
  input(view.element.querySelector('[aria-label="Secret 2 name"]'), 'NEW_TOKEN');
  input(view.element.querySelector('[aria-label="Secret 2 value"]'), 'fixture-secret');
  await settle();
  assert.equal(rows[1].name, 'NEW_TOKEN');
  assert.equal(rows[1].value, 'fixture-secret');
  view.element.querySelector('[aria-label="Remove secret TOKEN"]').click();
  await settle();
  assert.deepEqual(
    view.events.at(-1)[1].map((row) => row.name),
    ['NEW_TOKEN'],
  );
  await view.setProps({
    modelValue: Array.from({ length: 16 }, (_, key) => ({
      key,
      name: `KEY_${key}`,
      value: '',
      stored: false,
    })),
  });
  assert.equal(
    [...view.element.querySelectorAll('button')].find((button) =>
      button.textContent.includes('Add secret'),
    ).disabled,
    true,
  );
});

test('dialog guards cancellation while busy or dirty and exposes its close control', async () => {
  const confirm = vi.spyOn(window, 'confirm').mockReturnValue(false);
  const view = await mountView('components/ui/AppDialog.vue', {
    props: { title: 'Edit', titleId: 'edit-title', dirty: true },
    slots: { default: () => 'Form' },
  });
  const dialog = view.element.querySelector('dialog');
  dialog.dispatchEvent(new Event('pointerdown', { bubbles: true }));
  dialog.dispatchEvent(new Event('pointercancel', { bubbles: true }));
  assert.equal(dialog.open, true);
  assert.equal(dialog.getAttribute('aria-labelledby'), 'edit-title');
  const cancel = new Event('cancel', { bubbles: false, cancelable: true });
  dialog.dispatchEvent(cancel);
  assert.equal(cancel.defaultPrevented, true);
  assert.equal(view.events.length, 0);
  assert.equal(confirm.mock.calls.length, 1);
  await view.setProps({ busy: true, dirty: false, wide: true });
  view.instance.value.requestClose();
  assert.equal(view.events.length, 0);
  assert.match(dialog.className, /max-w-\[36rem\]/);
  await view.setProps({ busy: false });
  view.element.querySelector('button[aria-label="Close dialog"]').click();
  assert.deepEqual(view.events, [['close']]);
});
