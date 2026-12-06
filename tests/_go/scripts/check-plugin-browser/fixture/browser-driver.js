// Trusted fixture automation. The application bundle, native IDL and headers are
// unchanged; interact with rendered controls and observe real backend responses.
(async () => {
  const engine = new URL(document.currentScript.src).searchParams.get('engine');
  const report = { engine, userAgent: navigator.userAgent, ok: false };
  const pause = () => new Promise((resolve) => window.setTimeout(resolve, 100));
  const stats = async () => (await fetch('/fixture/stats')).json();

  function require(condition, description) {
    if (!condition) {
      throw new Error(description);
    }
  }

  async function until(operation, description) {
    const deadline = Date.now() + 20000;
    while (Date.now() < deadline) {
      const result = await operation();
      if (result) {
        return result;
      }
      await pause();
    }
    throw new Error(`Timed out: ${description}`);
  }

  function button(label) {
    return [...document.querySelectorAll('button')].find(
      (item) => item.textContent.trim() === label,
    );
  }

  try {
    if (window.location.pathname.startsWith('/fixture/browser-start/')) {
      const login = await fetch('/api/auth/login', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', 'X-Piped-Request': '1' },
        body: JSON.stringify({
          username: 'browser-check',
          password: 'plugin-browser-test-password',
        }),
      });
      require(login.status === 200, `fixture login: ${login.status}`);
      window.location.replace(`/plugins?fixture-browser=${engine}`);
      return;
    }

    const frame = document.createElement('iframe');
    frame.setAttribute('connectionallowlist', '()');
    report.reflected = frame.connectionAllowlist ?? null;
    require(report.reflected === null, 'expected native embedded enforcement to be unavailable');
    await until(() => button('Open'), 'plugin list');
    require(!button('Open').disabled, 'reviewed plugin must be enabled');
    button('Open').click();
    await until(
      () => document.body.textContent.includes('cannot enforce plugin network isolation'),
      'fail-closed notice',
    );
    require(document.querySelectorAll('iframe').length === 0, 'custom frame must be removed');
    report.notice = true;
    report.iframeCount = 0;

    button('Native options').click();
    await until(() => {
      const input = document.querySelector('#native-echo-value');
      const choice = document.querySelector('#native-echo-credential');
      return (
        input?.value === 'Saved draft' &&
        choice?.value === 'fixture-key' &&
        !button('Run native echo').disabled
      );
    }, 'loaded form values and SSH credential selection');
    const input = document.querySelector('#native-echo-value');
    input.value = `${engine} native WASI echo`;
    input.dispatchEvent(new window.Event('input', { bubbles: true }));
    require(!button('Run native echo').disabled, 'predefined form must remain enabled');
    button('Run native echo').click();
    const echo = await until(
      async () => (await stats()).actions.find((action) => action.action === 'echo'),
      'WASI echo response',
    );
    require(echo.status === 200 &&
      echo.result.data.input.value === input.value &&
      echo.result.data.input.credential ===
        'fixture-key', 'WASI echo must return submitted form input');
    report.echo = echo.result.data.input.value;
    await until(
      () => document.querySelector('[aria-label="Last sync"]')?.textContent.includes('succeeded'),
      'persisted native action status',
    );
    const syncSummary = document.querySelector('[aria-label="Last sync"]').textContent;
    require(/Last sync:\s+\d{2} [A-Z][a-z]{2}(?: \d{4})?, \d{2}:\d{2} \(succeeded\)/.test(
      syncSummary,
    ), 'status must show completion time and outcome together');
    require(!/Started:|Finished:|Outcome:/.test(
      syncSummary,
    ), 'status must omit separate timestamp labels');
    require(input.value ===
      `${engine} native WASI echo`, 'status refresh must preserve form values');
    require(Number.parseFloat(
      window.getComputedStyle(document.querySelector('[aria-label="Last sync"] dt')).marginRight,
    ) === 0, 'status uses normal text spacing without extra label margin');
    require(!syncSummary.includes('\u00a0'), 'status must not add nonbreaking-space padding');
    report.status = true;

    await until(() => !button('Check native action').disabled, 'predefined button');
    button('Check native action').click();
    await until(
      () =>
        document
          .querySelector('[aria-label="Native capability denied"]')
          ?.textContent.includes('true'),
      'rendered WASI capability denial',
    );
    report.observed = await stats();
    const denied = report.observed.actions.find((action) => action.action === 'unknown');
    require(denied?.status === 200 &&
      denied.result.data.denied === true, 'WASI must reject undeclared host capabilities');
    require(report.observed.documents.length === 0, 'app must never request custom code');
    require(Object.keys(report.observed.events).length ===
      0, 'custom network canaries must remain untouched');
    require(report.observed.actions.length ===
      3, 'load and predefined controls must each invoke one action');
    report.capabilityDenied = true;

    // Verify the server also withholds code when called by this real browser.
    const direct = await fetch('/api/plugins/browser-fixture/views/main/custom');
    require(direct.status === 403, 'direct custom-document request must be forbidden');
    require((await direct.json()).error ===
      'custom views require browser-enforced network isolation', 'direct request must return only the isolation error');
    report.directStatus = direct.status;
    report.ok = true;
  } catch (error) {
    report.error = error.message;
  }
  await fetch(`/fixture/browser-result/${engine}`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(report),
  });
})();
