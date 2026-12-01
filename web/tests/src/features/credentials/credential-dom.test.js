import assert from 'node:assert/strict';
import { test, vi } from 'vitest';
import { mountView } from '../../../support/component.js';
import { click, enter, submit } from '../../../support/dom.js';
import { credential } from '../../../support/resources.js';
import { deferred, settle } from '../../../support/component.js';

for (const mode of ['import', 'generate', 'rename']) {
  test(`credential ${mode} form sends only the fields required for its operation`, async () => {
    const request = vi.fn().mockResolvedValue({ credential });
    const view = await mountView('features/credentials/CredentialDialog.vue', {
      props: { mode, target: mode === 'rename' ? credential : null },
      request,
    });
    await enter(view.element.querySelector('#credential-name'), 'Updated fixture');
    if (mode === 'import') {
      await enter(view.element.querySelector('#credential-private-key'), 'fixture-private-key');
      await enter(
        view.element.querySelector('#credential-import-public-key'),
        credential.public_key,
      );
      await enter(view.element.querySelector('#credential-passphrase'), 'fixture-passphrase');
    }
    await submit(view.element.querySelector('form'));
    const [, options] = request.mock.calls[0];
    assert.equal(options.body.name, 'Updated fixture');
    assert.equal(options.method, mode === 'rename' ? 'PATCH' : 'POST');
    assert.equal(Object.hasOwn(options.body, 'private_key'), mode === 'import');
    assert.equal(view.events[0][0], 'saved');
    if (mode === 'import') {
      assert.equal(view.element.querySelector('#credential-private-key').value, '');
    }
  });
}

test('public-key display is read-only, selectable, and reports clipboard failures safely', async () => {
  const writeText = vi.fn().mockRejectedValueOnce(new Error('Denied')).mockResolvedValue(undefined);
  vi.stubGlobal('navigator', { clipboard: { writeText } });
  const view = await mountView('features/credentials/CredentialDialog.vue', {
    props: { mode: 'public', target: credential },
  });
  const key = view.element.querySelector('[aria-label="Public key"]');
  assert.equal(key.readOnly, true);
  key.focus();
  assert.equal(key.selectionEnd, key.value.length);
  await click(view.element.querySelector('[aria-label="Copy public key"]'));
  assert.match(view.element.textContent, /Select and copy/);
  await click(view.element.querySelector('[aria-label="Copy public key"]'));
  assert.match(view.element.textContent, /Public key copied/);
  assert.equal(writeText.mock.calls[1][0], credential.public_key);
  await click(
    [...view.element.querySelectorAll('button')].find(
      (button) => button.textContent.trim() === 'Close',
    ),
  );
  assert.equal(view.events[0][0], 'close');
});

test('key file inputs enforce different limits and preserve typed edits during asynchronous reads', async () => {
  const view = await mountView('features/credentials/CredentialDialog.vue', {
    props: { mode: 'import' },
  });
  const privateInput = view.element.querySelector('#credential-private-file');
  const publicInput = view.element.querySelector('#credential-public-file');
  const change = async (input, files) => {
    Object.defineProperty(input, 'files', { value: files, configurable: true });
    input.dispatchEvent(new Event('change', { bubbles: true }));
    await settle();
  };
  await change(privateInput, []);
  await change(privateInput, [new File(['fixture private key'], 'fixture.key')]);
  assert.equal(view.element.querySelector('#credential-private-key').value, 'fixture private key');
  await change(publicInput, [new File([credential.public_key], 'fixture.pub')]);
  assert.equal(
    view.element.querySelector('#credential-import-public-key').value,
    credential.public_key,
  );
  const oversized = { size: 8193, text: vi.fn() };
  await change(publicInput, [oversized]);
  assert.match(view.element.textContent, /at most 8 KiB/);
  assert.equal(oversized.text.mock.calls.length, 0);
  const pending = deferred();
  await change(privateInput, [{ size: 10, text: () => pending.promise }]);
  assert.equal(view.element.querySelector('button[type="submit"]').disabled, true);
  await enter(view.element.querySelector('#credential-private-key'), 'newer pasted key');
  pending.resolve('older file result');
  await settle();
  assert.equal(view.element.querySelector('#credential-private-key').value, 'newer pasted key');
});
