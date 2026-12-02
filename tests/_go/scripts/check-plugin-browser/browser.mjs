/* global WebSocket, setTimeout, clearTimeout */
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
  return { send, evaluate, navigate, reports, errors, logs, close: () => socket.close() };
}

async function testBrowser(mode) {
  const enabled = mode === 'embedded';
  const networkPolicy = mode !== 'unsupported';
  const flags = [
    '--headless=new',
    '--no-sandbox',
    '--no-first-run',
    '--no-default-browser-check',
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
  await clickButton(browser, 'Back to plugins');
  await clickButton(browser, 'Secrets');
  await until(
    () =>
      browser.evaluate(() => {
        const input = document.querySelector('#plugin-secret-token');
        return input && !input.closest('fieldset').disabled;
      }),
    'trusted secret form',
  );
  const geometry = await browser.evaluate(() => {
    const input = document.querySelector('#plugin-secret-token');
    const dialog = document.querySelector('dialog');
    const rect = input.getBoundingClientRect();
    const bounds = dialog.getBoundingClientRect();
    input.value = 'fixture-private-token';
    input.dispatchEvent(new window.Event('input', { bubbles: true }));
    return {
      type: input.type,
      contained: rect.left >= bounds.left && rect.right <= bounds.right,
      open: dialog.open,
    };
  });
  assert.deepEqual(geometry, { type: 'password', contained: true, open: true });
  await clickButton(browser, 'Save secrets');
  await until(
    () => browser.evaluate(() => !document.querySelector('dialog')),
    'saved secret dialog closes',
  );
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
      throw new Error('secret metadata leaked');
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
  await clickButton(browser, 'Secrets');
  await until(
    () => browser.evaluate(() => document.querySelector('dialog input[type="checkbox"]')),
    'configured secret removal',
  );
  assert.equal(
    await browser.evaluate(() => document.querySelector('#plugin-secret-token').value),
    '',
    'stored secret must not populate form',
  );
  await browser.evaluate(() => document.querySelector('dialog input[type="checkbox"]').click());
  await clickButton(browser, 'Save secrets');
  await until(
    () => browser.evaluate(() => !document.querySelector('dialog')),
    'removed secret dialog closes',
  );
  return { ...geometry, ...result, removalSaved: true };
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
    assert.equal(report.directStatus, 403);
    assert.deepEqual(report.observed.documents, []);
    assert.deepEqual(report.observed.events, {});
    assert.deepEqual(
      report.observed.actions.map((action) => action.action),
      ['echo', 'unknown'],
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
