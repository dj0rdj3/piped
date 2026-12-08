/* global WebSocket, setTimeout, clearTimeout, getComputedStyle */
import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { once } from 'node:events';
import { mkdir } from 'node:fs/promises';
import { argv, kill } from 'node:process';
import { setTimeout as delay } from 'node:timers/promises';

const origin = 'http://127.0.0.1:9095';
const chrome = '/ms-playwright/chromium-1248/chrome-linux64/chrome';
const enforcement = ['ConnectionAllowlists', 'ConnectionAllowlistEmbeddedEnforcement'];

async function until(operation, description, timeout = 20000) {
  const deadline = Date.now() + timeout;
  while (Date.now() < deadline) {
    const result = await operation();
    if (result) {
      return result;
    }
    await delay(100);
  }
  throw new Error(`Timed out: ${description}`);
}

async function available(url) {
  try {
    const response = await fetch(url);
    return response.ok && (await response.json());
  } catch {
    return false;
  }
}

async function connect() {
  const targets = await until(() => available('http://127.0.0.1:9222/json/list'), 'CDP');
  const socket = new WebSocket(
    targets.find((target) => target.type === 'page').webSocketDebuggerUrl,
  );
  await once(socket, 'open');
  let sequence = 0;
  const pending = new Map();
  const reports = [];
  const connectionTests = [];
  const dialogs = [];
  const errors = [];
  const logs = [];
  socket.addEventListener('close', () => {
    for (const entry of pending.values()) {
      clearTimeout(entry.timer);
      entry.reject(new Error('CDP connection closed.'));
    }
    pending.clear();
  });
  socket.addEventListener('message', ({ data }) => {
    const message = JSON.parse(data);
    if (message.id) {
      const entry = pending.get(message.id);
      if (!entry) {
        return;
      }
      pending.delete(message.id);
      clearTimeout(entry.timer);
      if (message.error) {
        entry.reject(new Error(JSON.stringify(message.error)));
      } else {
        entry.resolve(message.result);
      }
    }
    if (message.method === 'Page.javascriptDialogOpening') {
      dialogs.push(message.params);
    }
    if (message.method === 'Network.requestWillBeSent') {
      const request = message.params.request;
      if (request.url.endsWith('/actions/echo') && request.postData) {
        const report = JSON.parse(request.postData).input?.report;
        if (report) {
          reports.push(report);
        }
      }
    }
    if (message.method === 'Log.entryAdded') {
      logs.push(message.params.entry.text);
    }
    if (
      message.method === 'Network.responseReceived' &&
      message.params.response.url.endsWith('/connection-test')
    ) {
      connectionTests.push(message.params.response.status);
    }
    if (message.method === 'Runtime.exceptionThrown') {
      const exception = message.params.exceptionDetails;
      errors.push(exception.exception?.description || exception.text);
    }
  });
  const send = (method, params = {}) =>
    new Promise((resolve, reject) => {
      const id = ++sequence;
      const timer = setTimeout(() => {
        pending.delete(id);
        reject(new Error(`CDP command timed out: ${method}`));
      }, 10000);
      pending.set(id, { resolve, reject, timer });
      socket.send(JSON.stringify({ id, method, params }));
    });
  const evaluate = async (expression, ...arguments_) => {
    const source =
      typeof expression === 'function'
        ? `(${expression})(${arguments_.map((value) => JSON.stringify(value)).join(',')})`
        : expression;
    const result = await send('Runtime.evaluate', {
      expression: source,
      awaitPromise: true,
      returnByValue: true,
    });
    assert.equal(result.exceptionDetails, undefined, JSON.stringify(result.exceptionDetails));
    return result.result.value;
  };
  const navigate = async (path) => {
    await send('Page.navigate', { url: origin + path });
    await until(
      () =>
        evaluate(
          (expected) => window.location.pathname === expected && document.readyState === 'complete',
          path,
        ),
      path,
    );
  };
  await send('Page.enable');
  await send('Runtime.enable');
  await send('Network.enable');
  await send('Log.enable');
  return {
    send,
    evaluate,
    navigate,
    reports,
    connectionTests,
    dialogs,
    errors,
    logs,
    close: () => socket.close(),
  };
}

async function testBrowser(mode) {
  const enabled = mode === 'embedded';
  const networkPolicy = mode !== 'unsupported';
  const flags = [
    '--headless=new',
    '--no-sandbox',
    '--no-first-run',
    '--no-default-browser-check',
    // The isolated Linux container has no physical pointing device.
    '--blink-settings=availableHoverTypes=2,primaryHoverType=2,availablePointerTypes=4,primaryPointerType=4',
    // Include the only interface in this network-none container in ICE gathering.
    '--allow-loopback-in-peer-connection',
    '--remote-debugging-address=127.0.0.1',
    '--remote-debugging-port=9222',
    `--user-data-dir=/tmp/chrome-${mode}`,
    `--enable-features=${networkPolicy ? enforcement.join(',') : ''}`,
    `--disable-features=${networkPolicy ? '' : enforcement.join(',')}`,
    `${enabled ? '--enable-blink-features' : '--disable-blink-features'}=ConnectionAllowlistEmbeddedEnforcement`,
    'about:blank',
  ];
  const process = spawn(chrome, flags, {
    detached: true,
    stdio: ['ignore', 'ignore', 'pipe'],
    env: { XDG_CONFIG_HOME: '/tmp/chrome-config', XDG_CACHE_HOME: '/tmp/chrome-cache' },
  });
  let diagnostics = '';
  process.stderr.on('data', (data) => {
    diagnostics = (diagnostics + data).slice(-16000);
  });
  let browser;
  try {
    browser = await connect();
    await browser.send('Emulation.setDeviceMetricsOverride', {
      width: 1512,
      height: 1006,
      deviceScaleFactor: 1,
      mobile: false,
    });
    const version = await browser.send('Browser.getVersion');
    console.log(`Testing ${version.product}, native mode ${mode}`);
    const reflected = await browser.evaluate(() => {
      const frame = document.createElement('iframe');
      frame.setAttribute('connectionallowlist', '()');
      return frame.connectionAllowlist ?? null;
    });
    assert.equal(reflected, enabled ? '()' : null, 'native iframe IDL reflection');
    const probeResults = {};
    for (const policy of enabled ? ['unrestricted', 'restricted'] : ['restricted']) {
      await fetch(`${origin}/fixture/stats?reset=1`);
      await browser.navigate(`/fixture/probe/${policy}`);
      const probe = await until(
        () => browser.evaluate(() => window.probeResult || null),
        `${policy} probes`,
      );
      const observed = await (await fetch(`${origin}/fixture/stats`)).json();
      assert.equal(probe.error, undefined, JSON.stringify(probe));
      assert.notEqual(probe.worker, 'timeout', 'worker probe must finish');
      assert.notEqual(probe.descendant, 'timeout', 'descendant probe must finish');
      const blocked = networkPolicy && policy === 'restricted';
      for (const path of [
        '/fetch',
        '/xhr',
        '/image',
        '/beacon',
        '/websocket',
        '/worker',
        '/descendant',
        'stun',
      ]) {
        assert.equal(
          (observed.events[path] || 0) > 0,
          !blocked,
          `${policy}: ${path}: ${JSON.stringify({ probe, observed })}`,
        );
      }
      const navigationURL = 'http://127.0.0.1:9096/navigation';
      await browser.evaluate((url) => {
        window.location.href = url;
      }, navigationURL);
      let navigationError;
      if (blocked) {
        // Chromium rejects this before issuing a request or a loadingFailed event.
        navigationError = await until(
          () =>
            browser.evaluate(() => {
              if (
                window.location.protocol !== 'chrome-error:' ||
                !document.body?.innerText.includes('ERR_NETWORK_ACCESS_REVOKED')
              ) {
                return false;
              }
              return { url: window.location.href, text: document.body.innerText };
            }),
          'native navigation error page',
        );
        assert.match(
          navigationError.text,
          /ERR_NETWORK_ACCESS_REVOKED/,
          JSON.stringify(navigationError),
        );
      } else {
        await until(async () => {
          const latest = await (await fetch(`${origin}/fixture/stats`)).json();
          return latest.events['/navigation'];
        }, 'navigation positive control');
      }
      const navigated = await (await fetch(`${origin}/fixture/stats`)).json();
      assert.equal((navigated.events['/navigation'] || 0) > 0, !blocked, `${policy}: navigation`);
      probeResults[policy] = {
        probe,
        observed,
        navigation: { events: navigated.events['/navigation'] || 0, error: navigationError },
      };
    }
    await fetch(`${origin}/fixture/stats?reset=1`);
    await browser.navigate('/login');
    await fill(browser, '#username', 'browser-check');
    await fill(browser, '#password', 'plugin-browser-test-password');
    await clickButton(browser, 'Sign in');
    await until(
      () => browser.evaluate(() => !!document.querySelector('[aria-label="User menu"]')),
      'authenticated application',
    );
    const credentials = await testCredentials(browser, mode);
    // Each browser mode starts with an independent, empty connection in this
    // disposable fixture database, through the authenticated application API.
    await browser.evaluate(async () => {
      const metadata = await (await fetch('/api/plugins/browser-fixture/secrets')).json();
      if (metadata.secret_names.length || metadata.verify_certificates.provider === false) {
        const cleared = await fetch('/api/plugins/browser-fixture/secrets', {
          method: 'PUT',
          headers: { 'Content-Type': 'application/json', 'X-Piped-Request': '1' },
          body: JSON.stringify({
            version: metadata.version,
            secrets: metadata.secret_names.map((name) => ({ name, remove: true })),
            verify_certificates: { provider: true },
          }),
        });
        if (!cleared.ok) {
          throw new Error('fixture connection reset failed');
        }
      }
    });
    await browser.navigate('/plugins');
    await clickButton(browser, 'Open');
    if (enabled) {
      await until(() => browser.reports[0], `real SDK report (${browser.errors.join('; ')})`);
      assert.deepEqual(browser.reports[0], {
        parentDOM: 'denied',
        cookies: 'denied',
        storage: 'denied',
        echo: 'native browser echo',
        capabilityDenied: true,
        fetch: 'denied',
      });
    } else {
      await until(
        () =>
          browser.evaluate(() =>
            document.body.textContent.includes('cannot enforce plugin network isolation'),
          ),
        'unsupported browser notice',
      );
      assert.equal(await browser.evaluate(() => document.querySelectorAll('iframe').length), 0);
    }
    await until(
      () =>
        browser.evaluate(() =>
          [...document.querySelectorAll('button')].some(
            (button) => button.textContent.trim() === 'Check native action' && !button.disabled,
          ),
        ),
      'previous view action completed',
    );
    await clickButton(browser, 'Native options');
    await until(
      () =>
        browser.evaluate(() => {
          const name = document.querySelector('#native-echo-value');
          const choice = document.querySelector('#native-echo-credential');
          return (
            name?.value === 'Saved draft' &&
            choice?.value === 'fixture-key' &&
            choice.options.length === 2
          );
        }),
      'saved native options and SSH credential selection',
    );
    await clickButton(browser, 'Check native action');
    await until(
      () =>
        browser.evaluate(() =>
          document
            .querySelector('[aria-label="Native capability denied"]')
            ?.textContent.includes('true'),
        ),
      'native WASI capability denial',
    );
    const observed = await (await fetch(`${origin}/fixture/stats`)).json();
    assert.deepEqual(observed.events, {}, 'plugin must not reach canary sinks');
    assert.equal(observed.documents.length, enabled ? 1 : 0, JSON.stringify(observed.documents));
    if (enabled) {
      assert.deepEqual(observed.documents[0], { requirement: '()', destination: 'iframe' });
    }
    assert.deepEqual(browser.errors, [], 'uncaught browser errors');
    const storage = await testPluginStorage(browser);
    const workflow = await testPluginWorkflow(browser);
    const configurations = await testPluginConfigurations(browser, mode);
    assert.deepEqual(browser.errors, [], 'secret/storage controls must not throw browser errors');
    await clickControl(browser, 'User menu');
    await clickButton(browser, 'Logout');
    await until(
      () => browser.evaluate(() => !!document.querySelector('#signin-title')),
      'logout returns to sign in',
    );
    assert.equal(
      await browser.evaluate(async () => (await fetch('/api/auth/me')).status),
      401,
      'logout revokes the browser session',
    );
    return {
      version,
      flags,
      reflected,
      probeResults,
      report: browser.reports[0],
      observed,
      storage,
      workflow,
      configurations,
      credentials,
      logoutRevoked: true,
    };
  } catch (error) {
    console.error(browser?.logs);
    console.error(diagnostics);
    throw error;
  } finally {
    browser?.close();
    await terminate(process);
  }
}

async function fill(browser, selector, value) {
  await until(
    () =>
      browser.evaluate(
        (selector, value) => {
          const input = document.querySelector(selector);
          if (!input || input.disabled) {
            return false;
          }
          input.value = value;
          input.dispatchEvent(new window.Event('input', { bubbles: true }));
          return true;
        },
        selector,
        value,
      ),
    `input: ${selector}`,
  );
}

async function clickControl(browser, label) {
  await until(
    () =>
      browser.evaluate((label) => {
        const control = [...document.querySelectorAll('button')].find(
          (item) => item.getAttribute('aria-label') === label,
        );
        if (!control || control.disabled) {
          return false;
        }
        control.click();
        return true;
      }, label),
    `control: ${label}`,
  );
}

async function testCredentials(browser, mode) {
  const name = `Browser key ${mode}`;
  const renamed = `${name} renamed`;
  await browser.navigate('/credentials');
  await clickButton(browser, 'Generate key');
  await fill(browser, '#credential-name', name);
  // The dialog and toolbar share this label; submit the actual form.
  await browser.evaluate(() => document.querySelector('dialog form').requestSubmit());
  await until(
    () => browser.evaluate(() => !!document.querySelector('#credential-public-key')),
    'generated public key',
  );
  const publicKey = await browser.evaluate(
    () => document.querySelector('#credential-public-key').value,
  );
  assert.match(publicKey, /^ssh-ed25519 [A-Za-z0-9+/=]+ /);
  assert.equal(
    await browser.evaluate(() => document.body.textContent.includes('PRIVATE KEY')),
    false,
    'private material must never appear in the page',
  );
  await clickButton(browser, 'Close');
  await clickControl(browser, `Rename ${name}`);
  await fill(browser, '#credential-name', renamed);
  await clickButton(browser, 'Save name');
  await clickControl(browser, `Show public key for ${renamed}`);
  assert.equal(
    await browser.evaluate(() => document.querySelector('#credential-public-key').value),
    publicKey,
    'renaming preserves the SSH identity',
  );
  await clickButton(browser, 'Close');
  await clickControl(browser, `Remove ${renamed}`);
  await clickButton(browser, 'Remove credential');
  await until(
    () => browser.evaluate(() => !document.querySelector('dialog')),
    'credential deletion completes',
  );
  await browser.navigate('/credentials');
  await until(
    () => browser.evaluate(() => document.body.textContent.includes('No SSH keys.')),
    'deleted credential stays absent after reload',
  );
  return { generated: true, publicIdentityPreserved: true, deletedAfterReload: true };
}

async function testPluginStorage(browser) {
  // Continue in the native view selected above. Reopening the custom view starts
  // its asynchronous probes, which would contend with the native load action.
  await until(
    () =>
      browser.evaluate(() => {
        const input = document.querySelector('#plugin-secret-token');
        const options = document.querySelector('#native-echo-value');
        const button = [...document.querySelectorAll('button')].find(
          (item) => item.textContent.trim() === 'Run native echo',
        );
        return (
          input &&
          !input.closest('fieldset').disabled &&
          options?.value === 'Saved draft' &&
          button &&
          !button.disabled
        );
      }),
    'inline connection form',
  );
  const fields = await browser.evaluate(() =>
    ['address', 'token-username', 'token'].map((name) => {
      const input = document.querySelector('#plugin-secret-' + name);
      return { type: input.type, placeholder: input.placeholder, empty: input.value === '' };
    }),
  );
  assert.deepEqual(fields, [
    { type: 'url', placeholder: 'https://pve.example.com:8006', empty: true },
    { type: 'text', placeholder: 'user@realm!token-name', empty: true },
    { type: 'password', placeholder: 'xxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx', empty: true },
  ]);
  const geometry = await browser.evaluate(() => {
    const input = document.querySelector('#plugin-secret-token');
    const form = input.closest('form');
    const main = document.querySelector('main');
    const back = [...document.querySelectorAll('button')].find(
      (button) => button.textContent.trim() === 'Back to plugins',
    );
    const heading = document.querySelector('h1');
    const rect = input.getBoundingClientRect();
    const bounds = form.getBoundingClientRect();
    const backBounds = back.getBoundingClientRect();
    input.value = 'fixture-private-token';
    input.dispatchEvent(new window.Event('input', { bubbles: true }));
    return {
      type: input.type,
      contained: rect.left >= bounds.left && rect.right <= bounds.right,
      inline: !document.querySelector('dialog'),
      centered:
        Math.abs(
          (bounds.left + bounds.right) / 2 -
            (main.parentElement.getBoundingClientRect().left +
              main.parentElement.getBoundingClientRect().right) /
              2,
        ) < 2,
      backAtTopLeft:
        backBounds.bottom < heading.getBoundingClientRect().top &&
        Math.abs(backBounds.left - rect.left) < 1,
    };
  });
  assert.deepEqual(geometry, {
    type: 'password',
    contained: true,
    inline: true,
    backAtTopLeft: true,
    centered: true,
  });
  const connectionMetadata = () =>
    browser.evaluate(async () => {
      const response = await fetch('/api/plugins/browser-fixture/secrets');
      if (response.status !== 200) {
        throw new Error('connection metadata read failed');
      }
      return response.json();
    });
  const connectionBefore = await connectionMetadata();
  assert.equal(
    await browser.evaluate(
      () =>
        [...document.querySelectorAll('label')]
          .find((label) => label.textContent.trim() === 'Verify server certificate')
          ?.querySelector('input').checked,
    ),
    true,
    'certificate verification starts enabled',
  );
  await browser.evaluate(() =>
    [...document.querySelectorAll('label')]
      .find((label) => label.textContent.trim() === 'Verify server certificate')
      .querySelector('input')
      .click(),
  );
  await until(
    () =>
      browser.evaluate(() =>
        document.body.textContent.includes("the server's identity is not verified"),
      ),
    'explicit certificate exception warning',
  );
  const previousTests = browser.connectionTests.length;
  await clickButton(browser, 'Test connection');
  await until(
    () => browser.connectionTests.length > previousTests,
    'current connection values tested without saving',
  );
  assert.equal(browser.connectionTests.at(-1), 204, 'connection test must succeed');
  await until(
    () =>
      browser.evaluate(() => {
        const button = [...document.querySelectorAll('button')].find(
          (item) => item.textContent.trim() === 'Test connection',
        );
        return button && !button.disabled;
      }),
    'connection controls available after testing',
  );
  assert.equal(
    await browser.evaluate(() => document.body.textContent.includes('Connection successful.')),
    false,
    'successful connection testing must complete silently',
  );
  assert.equal(
    await browser.evaluate(() => document.querySelector('#plugin-secret-token').value),
    'fixture-private-token',
    'testing must retain current form values',
  );
  const unsaved = await connectionMetadata();
  assert.deepEqual(unsaved, connectionBefore, 'testing must not save drafts or advance versions');
  await clickButton(browser, 'Save connection');
  await until(
    () =>
      browser.evaluate(
        () =>
          document
            .querySelector('#plugin-secret-token')
            .parentElement.querySelector('input[type="checkbox"]') &&
          document.querySelector('#plugin-secret-token').value === '',
      ),
    'saved connection clears plaintext and updates configured state',
  );
  assert.deepEqual((await connectionMetadata()).verify_certificates, { provider: false });
  const result = await browser.evaluate(async () => {
    const request = async (path, method = 'GET', body) => {
      const response = await fetch('/api/plugins/browser-fixture' + path, {
        method,
        headers: { 'Content-Type': 'application/json', 'X-Piped-Request': '1' },
        ...(body ? { body: JSON.stringify(body) } : {}),
      });
      if (response.status !== 200) {
        throw new Error('fixture operation failed: ' + response.status);
      }
      return response.json();
    };
    const metadata = await request('/secrets');
    if (JSON.stringify(metadata).includes('fixture-private-token')) {
      throw new Error('connection metadata leaked');
    }
    const secret = await request('/actions/secret', 'POST', { input: { name: 'token' } });
    const write = await request('/actions/files', 'POST', {
      input: { operation: 'write', name: 'state.bin', data: 'AP8B' },
    });
    const read = await request('/actions/files', 'POST', {
      input: { operation: 'read', name: 'state.bin' },
    });
    return {
      configured: metadata.secret_names,
      secretUsed: secret.data.matches,
      fileWritten: !write.data.denied,
      fileRead: read.data.value,
    };
  });
  assert.deepEqual(result, {
    configured: ['token'],
    secretUsed: true,
    fileWritten: true,
    fileRead: 'AP8B',
  });
  assert.equal(
    await browser.evaluate(() => document.querySelector('#plugin-secret-token').value),
    '',
    'stored token must not populate the form',
  );
  await browser.evaluate(() =>
    document
      .querySelector('#plugin-secret-token')
      .parentElement.querySelector('input[type="checkbox"]')
      .click(),
  );
  await clickButton(browser, 'Save connection');
  await until(
    () =>
      browser.evaluate(
        () =>
          !document
            .querySelector('#plugin-secret-token')
            .parentElement.querySelector('input[type="checkbox"]'),
      ),
    'removed connection value updates metadata in place',
  );
  return { ...geometry, ...result, draftConnectionTested: true, removalSaved: true };
}

async function testPluginWorkflow(browser) {
  await clickButton(browser, 'Import options');
  await until(
    () =>
      browser.evaluate(
        () => document.querySelector('#workflow-options-value')?.value === 'Saved draft',
      ),
    'workflow options loaded',
  );
  const actions = () =>
    browser.evaluate(() =>
      [...document.querySelectorAll('form button')].map((button) => button.textContent.trim()),
    );
  assert.deepEqual(await actions(), ['Preview', 'Sync']);
  const metadata = () =>
    browser.evaluate(async () => (await fetch('/api/plugins/browser-fixture/secrets')).json());
  const before = await metadata();
  await fill(browser, '#plugin-secret-token', 'fixture-private-token');
  await fill(browser, '#plugin-secret-address', 'https://fixture.test');
  await fill(browser, '#plugin-secret-token-username', 'user@pve!fixture');
  await fill(browser, '#workflow-options-value', 'Import draft');
  await until(
    async () =>
      JSON.stringify(await actions()) ===
      JSON.stringify(['Test connection and preview', 'Save and sync']),
    'dirty workflow labels',
  );
  await clickButton(browser, 'Test connection and preview');
  await until(
    () =>
      browser.evaluate(
        () =>
          !document.querySelector('#plugin-secret-token').closest('fieldset').disabled &&
          [...document.querySelectorAll('form button')].every((button) => !button.disabled),
      ),
    'test and preview finished',
  );
  assert.deepEqual(await metadata(), before, 'preview must not save connection drafts');
  assert.equal(
    await browser.evaluate(() => document.querySelector('#plugin-secret-token').value),
    'fixture-private-token',
  );
  assert.equal(
    await browser.evaluate(() => document.querySelector('#workflow-options-value').value),
    'Import draft',
  );
  assert.deepEqual(await actions(), ['Test connection and preview', 'Save and sync']);
  await clickButton(browser, 'Save and sync');
  await until(
    async () =>
      JSON.stringify(await actions()) === JSON.stringify(['Preview', 'Sync']) &&
      (await browser.evaluate(() =>
        [...document.querySelectorAll('form button')].every((button) => !button.disabled),
      )),
    'save and sync finished',
  );
  const saved = await metadata();
  assert.equal(saved.version, before.version + 1);
  assert.deepEqual(saved.secret_names, ['address', 'token', 'token-username']);
  await clickButton(browser, 'Sync');
  await until(
    () =>
      browser.evaluate(() =>
        [...document.querySelectorAll('form button')].every((button) => !button.disabled),
      ),
    'clean sync finished',
  );
  assert.deepEqual(await metadata(), saved, 'clean sync must not resave connection');
  await clickButton(browser, 'Preview');
  await until(
    () =>
      browser.evaluate(() =>
        [...document.querySelectorAll('form button')].every((button) => !button.disabled),
      ),
    'clean preview finished',
  );
  assert.deepEqual(await metadata(), saved, 'clean preview must not save');
  return {
    twoActions: true,
    dirtyLabels: true,
    previewPreservedDrafts: true,
    savedWithSync: true,
    cleanSyncSkippedSave: true,
  };
}

async function testPluginConfigurations(browser, mode) {
  const tabs = await browser.evaluate(() => {
    const list = document.querySelector('[role="tablist"]');
    const selected = list.querySelector('[role="tab"][aria-selected="true"]').parentElement;
    const add = [...document.querySelectorAll('button')].find(
      (item) => item.textContent.trim() === 'New server',
    );
    const activeStyle = getComputedStyle(selected);
    const addStyle = getComputedStyle(add);
    return {
      noVerticalOverflow: list.scrollHeight <= list.clientHeight,
      selectedUnderline: activeStyle.borderBottomWidth,
      selectedTopBorder: activeStyle.borderTopWidth,
      selectedSideBorder: activeStyle.borderLeftWidth,
      selectedBackground: activeStyle.backgroundColor,
      selectedRadius: getComputedStyle(selected.querySelector('[role="tab"]')).borderTopLeftRadius,
      newRadius: addStyle.borderTopLeftRadius,
      newTopBorder: addStyle.borderTopWidth,
      newSideBorder: addStyle.borderLeftWidth,
      selectedAccent: activeStyle.borderBottomColor,
      newUnderline: addStyle.borderBottomWidth,
      newAccent: addStyle.borderBottomColor,
      newBackground: addStyle.backgroundColor,
    };
  });
  assert.equal(tabs.noVerticalOverflow, true, 'server tabs must not have vertical overflow');
  assert.equal(tabs.selectedUnderline, '2px');
  assert.equal(tabs.selectedTopBorder, '0px');
  assert.equal(tabs.selectedSideBorder, '0px');
  assert.equal(tabs.selectedBackground, 'rgba(0, 0, 0, 0)');
  assert.equal(tabs.newTopBorder, '0px');
  assert.equal(tabs.selectedRadius, '0px');
  assert.equal(tabs.newRadius, '0px');
  assert.equal(tabs.newSideBorder, '0px');
  assert.equal(tabs.newUnderline, '2px');
  assert.equal(
    tabs.selectedAccent,
    tabs.newAccent,
    'selected and New server share an accent underline',
  );
  assert.equal(tabs.newBackground, 'rgba(0, 0, 0, 0)', 'New server has no background');
  const before = await browser.evaluate(async () =>
    (await fetch('/api/plugins/browser-fixture/secrets')).json(),
  );
  const tableLayout = await browser.evaluate(() => {
    const table = document
      .querySelector('section[aria-label="Import preview"]')
      .getBoundingClientRect();
    const form = document.querySelector('#plugin-secret-address').getBoundingClientRect();
    const main = document.querySelector('main');
    const page = main.getBoundingClientRect();
    const padding = Number.parseFloat(getComputedStyle(main).paddingLeft);
    return {
      widerThanForm: table.width > form.width + 200,
      fillsPage:
        Math.abs(table.left - page.left - padding) < 1 &&
        Math.abs(table.right - page.right + padding) < 1,
      formCentered: Math.abs((form.left + form.right - page.left - page.right) / 2) < 1,
      formWidth: form.width,
    };
  });
  assert.equal(tableLayout.widerThanForm, true, 'preview table uses the wider page');
  assert.equal(tableLayout.fillsPage, true, 'preview table aligns with other pages');
  assert.equal(tableLayout.formCentered, true);
  assert.ok(tableLayout.formWidth <= 576, 'settings keep their readable width');
  await clickButton(browser, 'New server');
  await until(
    () => browser.evaluate(() => document.activeElement?.id === 'plugin-configuration-name'),
    'new server focuses its name input',
  );
  const addLayout = await browser.evaluate(() => {
    const input = document.querySelector('#plugin-configuration-name').getBoundingClientRect();
    const add = document
      .querySelector('#plugin-new-server button[type="submit"]')
      .getBoundingClientRect();
    return {
      rightOfField: add.left > input.right,
      aligned: Math.abs(add.top - input.top) < 1 && Math.abs(add.bottom - input.bottom) < 1,
    };
  });
  assert.deepEqual(
    addLayout,
    { rightOfField: true, aligned: true },
    'Add sits beside the server-name input at the same height',
  );
  await fill(browser, '#plugin-configuration-name', 'Independent server');
  await browser.send('Input.dispatchKeyEvent', {
    type: 'keyDown',
    key: 'Escape',
    code: 'Escape',
    windowsVirtualKeyCode: 27,
  });
  await browser.send('Input.dispatchKeyEvent', {
    type: 'keyUp',
    key: 'Escape',
    code: 'Escape',
    windowsVirtualKeyCode: 27,
  });
  await until(
    () =>
      browser.evaluate(
        () =>
          !document.querySelector('#plugin-new-server') &&
          document.activeElement?.textContent.trim() === 'New server',
      ),
    'Escape closes New server and restores focus',
  );
  await clickButton(browser, 'New server');
  await until(
    () =>
      browser.evaluate(
        () =>
          document.activeElement?.id === 'plugin-configuration-name' &&
          document.activeElement.value === 'Independent server',
      ),
    'reopening retains the server name',
  );
  await browser.send('Input.dispatchKeyEvent', {
    type: 'keyDown',
    key: 'Enter',
    code: 'Enter',
    windowsVirtualKeyCode: 13,
    text: '\r',
    unmodifiedText: '\r',
  });
  await browser.send('Input.dispatchKeyEvent', {
    type: 'keyUp',
    key: 'Enter',
    code: 'Enter',
    windowsVirtualKeyCode: 13,
  });
  const id = await until(
    () =>
      browser.evaluate(() => {
        const selector = document.querySelector('[role="tab"][aria-selected="true"]');
        const ready = document.querySelector('#workflow-options-value')?.value === 'Saved draft';
        return (
          ready &&
          selector?.id.startsWith('server-tab-config-') &&
          selector.id.slice('server-tab-'.length)
        );
      }),
    'independent configuration form',
  );
  await until(
    () => browser.evaluate(() => document.activeElement?.id === 'plugin-secret-address'),
    'new server focuses its Address input after loading',
  );
  assert.equal(
    await browser.evaluate(() => window.matchMedia('(hover: hover)').matches),
    true,
    'desktop hover support',
  );
  const hoverBackgrounds = [];
  for (const selector of [
    '#server-tab-browser-fixture',
    `#server-tab-${id}`,
    '[aria-controls="plugin-new-server"]',
  ]) {
    const point = await browser.evaluate((selector) => {
      document.querySelector(selector).scrollIntoView({ block: 'center', inline: 'nearest' });
      const rect = document.querySelector(selector).getBoundingClientRect();
      return { x: rect.x + rect.width / 2, y: rect.y + rect.height / 2 };
    }, selector);
    await browser.send('Input.dispatchMouseEvent', { type: 'mouseMoved', ...point });
    const background = await until(
      () =>
        browser.evaluate((selector) => {
          const element = document.querySelector(selector);
          const target = element.getAttribute('role') === 'tab' ? element.parentElement : element;
          const canvas = document.createElement('canvas');
          canvas.width = canvas.height = 1;
          const context = canvas.getContext('2d');
          context.fillStyle = getComputedStyle(target).backgroundColor;
          context.fillRect(0, 0, 1, 1);
          const pixel = [...context.getImageData(0, 0, 1, 1).data];
          return pixel[3] === 128 && pixel;
        }, selector),
      `subtle tab hover background: ${selector}`,
    );
    assert.equal(background[0], background[1], 'hover background must be neutral');
    assert.equal(background[1], background[2], 'hover background must be neutral');
    hoverBackgrounds.push(background);
  }
  assert.equal(
    new Set(hoverBackgrounds.map((pixel) => JSON.stringify(pixel))).size,
    1,
    'selected, inactive and New server tabs share one hover background',
  );
  await browser.send('Input.dispatchMouseEvent', { type: 'mouseMoved', x: 0, y: 0 });
  const empty = await browser.evaluate(
    async (id) => (await fetch(`/api/plugins/${id}/secrets`)).json(),
    id,
  );
  assert.deepEqual(
    empty,
    { version: 0, secret_names: [], verify_certificates: {} },
    'new configurations must not inherit secrets',
  );
  assert.equal(
    await browser.evaluate(
      () =>
        [...document.querySelectorAll('label')]
          .find((label) => label.textContent.trim() === 'Verify server certificate')
          ?.querySelector('input').checked,
    ),
    true,
    "new servers must not inherit another server's certificate exception",
  );
  await fill(browser, '#plugin-secret-token', 'independent-private-token');
  await fill(browser, '#plugin-secret-address', 'https://independent.test');
  await fill(browser, '#plugin-secret-token-username', 'user@pve!independent');
  await fill(browser, '#workflow-options-value', 'Independent draft');
  await clickButton(browser, 'Save and sync');
  await until(
    () =>
      browser.evaluate(() =>
        [...document.querySelectorAll('form button')].some(
          (button) => button.textContent.trim() === 'Sync' && !button.disabled,
        ),
      ),
    'independent sync completed',
  );
  const saved = await browser.evaluate(
    async (id) => (await fetch(`/api/plugins/${id}/secrets`)).json(),
    id,
  );
  assert.deepEqual(saved, {
    version: 1,
    secret_names: ['address', 'token', 'token-username'],
    verify_certificates: { provider: true },
  });
  assert.deepEqual(
    await browser.evaluate(async () =>
      (await fetch('/api/plugins/browser-fixture/secrets')).json(),
    ),
    before,
    'independent connection changes must preserve Default',
  );
  const dialogCount = browser.dialogs.length;
  const removing = clickControl(browser, 'Remove server Independent server');
  await until(() => browser.dialogs.length > dialogCount, 'configuration removal confirmation');
  assert.match(browser.dialogs.at(-1).message, /Imported hosts.*kept/);
  await browser.send('Page.handleJavaScriptDialog', { accept: true });
  await removing;
  await until(
    () =>
      browser.evaluate(
        () =>
          document.querySelector('[role="tab"][aria-selected="true"]')?.id ===
            'server-tab-browser-fixture' &&
          document.querySelector('#workflow-options-value')?.value === 'Saved draft',
      ),
    'default configuration restored',
  );
  const removed = await browser.evaluate(
    async (id) => (await fetch(`/api/plugins/${id}/secrets`)).status,
    id,
  );
  assert.equal(removed, 404);
  let defaultRemoved = false;
  if (mode === 'unsupported') {
    const count = browser.dialogs.length;
    const removal = clickControl(browser, 'Remove server Default');
    await until(() => browser.dialogs.length > count, 'Default removal confirmation');
    assert.match(browser.dialogs.at(-1).message, /Remove server "Default"/);
    await browser.send('Page.handleJavaScriptDialog', { accept: true });
    await removal;
    await until(
      () =>
        browser.evaluate(
          () =>
            !document.querySelector('[role="tab"]') &&
            !!document.querySelector('#plugin-new-server'),
        ),
      'empty server list',
    );
    assert.equal(
      await browser.evaluate(
        async () => (await fetch('/api/plugins/browser-fixture/secrets')).status,
      ),
      404,
    );
    await clickButton(browser, 'Back to plugins');
    await clickButton(browser, 'Open');
    await until(
      () => browser.evaluate(() => !!document.querySelector('#plugin-new-server')),
      'empty server list after reopening',
    );
    assert.equal(
      await browser.evaluate(() => document.querySelector('#plugin-server-settings') === null),
      true,
    );
    await fill(browser, '#plugin-configuration-name', 'Replacement server');
    await clickButton(browser, 'Add');
    await until(
      () =>
        browser.evaluate(
          () =>
            document.querySelector('[role="tab"][aria-selected="true"]')?.textContent.trim() ===
              'Replacement server' && !!document.querySelector('#plugin-server-settings'),
        ),
      'replacement server settings',
    );
    await clickButton(browser, 'Import options');
    await until(
      () =>
        browser.evaluate(
          () => document.querySelector('#workflow-options-value')?.value === 'Saved draft',
        ),
      'replacement server options',
    );
    defaultRemoved = true;
  }
  return {
    created: true,
    isolatedSecrets: true,
    removed: true,
    defaultPreserved: !defaultRemoved,
    defaultRemoved,
    hoverBackgrounds,
    addLayout,
    tableLayout,
    tabs,
  };
}

async function clickButton(browser, label) {
  await until(
    () =>
      browser.evaluate((text) => {
        const button = [...document.querySelectorAll('button')].find(
          (item) => item.textContent.trim() === text,
        );
        if (!button || button.disabled) {
          return false;
        }
        button.click();
        return true;
      }, label),
    `button: ${label}`,
  );
}

async function testUnsupportedEngine(engine) {
  const profile = `/tmp/${engine}-profile`;
  await mkdir(profile, { recursive: true });
  const url = `${origin}/fixture/browser-start/${engine}`;
  const executable =
    engine === 'firefox'
      ? '/ms-playwright/firefox-1555/firefox/firefox'
      : '/ms-playwright/webkit-2370/pw_run.sh';
  const flags =
    engine === 'firefox'
      ? ['--headless', '--no-remote', '--profile', profile, url]
      : ['--headless', `--user-data-dir=${profile}`, url];
  await fetch(`${origin}/fixture/stats?reset=1`);
  const child = spawn(executable, flags, {
    detached: true,
    stdio: ['ignore', 'ignore', 'pipe'],
    env: {
      PATH: '/usr/bin:/bin',
      XDG_CONFIG_HOME: '/tmp/browser-config',
      XDG_CACHE_HOME: '/tmp/browser-cache',
      XDG_DATA_HOME: '/tmp/browser-data',
    },
  });
  let diagnostics = '';
  child.stderr.on('data', (data) => {
    diagnostics = (diagnostics + data).slice(-16000);
  });
  try {
    const report = await until(
      async () => {
        assert.equal(child.exitCode, null, `${engine} exited early: ${diagnostics}`);
        assert.equal(child.signalCode, null, `${engine} was terminated: ${diagnostics}`);
        const stats = await (await fetch(`${origin}/fixture/stats`)).json();
        return stats.reports[engine];
      },
      `${engine} real-browser report`,
      60000,
    );
    assert.equal(report.ok, true, JSON.stringify(report));
    assert.equal(report.reflected, null);
    assert.equal(report.notice, true);
    assert.equal(report.iframeCount, 0);
    assert.equal(report.echo, `${engine} native WASI echo`);
    assert.equal(report.capabilityDenied, true);
    assert.equal(report.status, true);
    assert.equal(report.directStatus, 403);
    assert.deepEqual(report.observed.documents, []);
    assert.deepEqual(report.observed.events, {});
    assert.deepEqual(
      report.observed.actions.map((action) => action.action),
      ['native-options', 'echo', 'unknown'],
    );
    console.log(
      `Testing ${engine}: ${report.userAgent}: fail-closed UI, form echo and WASI capability denial passed`,
    );
    return { executable, flags, ...report };
  } catch (error) {
    console.error(diagnostics);
    throw error;
  } finally {
    await terminate(child);
  }
}

const fixture = spawn('/work/fixture', [], {
  detached: true,
  stdio: ['ignore', 'inherit', 'inherit'],
});
try {
  await until(() => available(`${origin}/api/health`), 'fixture server');
  const engine = argv[2];
  assert.ok(['chromium', 'firefox', 'webkit'].includes(engine), 'choose a browser engine');
  const results = {};
  if (engine === 'chromium') {
    results.embedded = await testBrowser('embedded');
    results.responseOnly = await testBrowser('response-only');
    results.unsupported = await testBrowser('unsupported');
  } else {
    results[engine] = await testUnsupportedEngine(engine);
  }
  console.log(`BROWSER_RESULT=${JSON.stringify(results)}`);
} finally {
  await terminate(fixture);
}

async function terminate(child) {
  const running = child.exitCode === null && child.signalCode === null;
  const exit = running ? once(child, 'exit') : null;
  // WebKit's shell launcher does not exec MiniBrowser. Terminate its entire
  // private process group so descendants cannot retain the diagnostic pipe.
  signalGroup(child, 'SIGTERM');
  if (exit) {
    await Promise.race([exit, delay(2000, undefined, { ref: false })]);
  }
  signalGroup(child, 'SIGKILL');
  if (exit) {
    await exit;
  }
  child.stderr?.destroy();
}

function signalGroup(child, signal) {
  try {
    kill(-child.pid, signal);
  } catch (error) {
    if (error.code !== 'ESRCH') {
      throw error;
    }
  }
}
