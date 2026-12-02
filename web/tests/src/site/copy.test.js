import { beforeEach, expect, test, vi } from 'vitest';
import { initializeCopyButtons } from '../../../site/copy.js';

beforeEach(() => {
  document.body.innerHTML = `
    <button hidden data-copy="example" type="button" aria-live="polite">Copy</button>
    <pre><code id="example">printf '\\u2603'\n  echo &lt;safe&gt;\n</code></pre>
    <button hidden data-copy="missing" type="button">Copy missing</button>
  `;
});

test('clipboard enhancement leaves native content available when the API is unavailable', () => {
  initializeCopyButtons(document, undefined);
  initializeCopyButtons(document, {});
  expect(document.querySelector('button').hidden).toBe(true);
  expect(document.querySelector('code').textContent).toBe("printf '\\u2603'\n  echo <safe>\n");
});

test('copy preserves exact whitespace and text and skips invalid targets', async () => {
  document.querySelector('code').textContent = '  echo "\u2603 <tag>"\n\n';
  const clipboard = { writeText: vi.fn().mockResolvedValue() };
  initializeCopyButtons(document, clipboard);
  const [copy, missing] = document.querySelectorAll('button');
  expect(copy.hidden).toBe(false);
  expect(missing.hidden).toBe(true);
  copy.click();
  expect(copy.disabled).toBe(true);
  copy.click();
  await vi.waitFor(() => expect(copy.textContent).toBe('Copied'));
  expect(clipboard.writeText).toHaveBeenCalledExactlyOnceWith('  echo "\u2603 <tag>"\n\n');
  expect(copy.disabled).toBe(false);
  expect(copy.getAttribute('aria-live')).toBe('polite');
});

test('denied clipboard access gives a usable fallback without disclosing errors', async () => {
  const clipboard = { writeText: vi.fn().mockRejectedValue(new Error('private diagnostic')) };
  initializeCopyButtons(document, clipboard);
  const copy = document.querySelector('button');
  copy.click();
  await vi.waitFor(() => expect(copy.textContent).toBe('Select and copy the code below'));
  expect(copy.disabled).toBe(false);
  expect(document.body.textContent).not.toContain('private diagnostic');
  expect(document.querySelector('code').textContent).toContain('echo <safe>');
  clipboard.writeText.mockResolvedValue();
  copy.click();
  await vi.waitFor(() => expect(copy.textContent).toBe('Copied'));
  expect(clipboard.writeText).toHaveBeenCalledTimes(2);
});

test('module startup enables copy on the actual document', async () => {
  const clipboard = { writeText: vi.fn().mockResolvedValue() };
  vi.stubGlobal('navigator', { clipboard });
  vi.resetModules();
  await import('../../../site/copy.js');
  const copy = document.querySelector('button');
  expect(copy.hidden).toBe(false);
  copy.click();
  await vi.waitFor(() => expect(copy.textContent).toBe('Copied'));
  expect(clipboard.writeText).toHaveBeenCalledExactlyOnceWith("printf '\\u2603'\n  echo <safe>\n");
});
