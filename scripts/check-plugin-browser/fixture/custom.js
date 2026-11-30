(async () => {
  const report = {};
  try {
    await window.PipedPlugin.ready;
    try {
      void window.parent.document.body;
      report.parentDOM = 'exposed';
    } catch {
      report.parentDOM = 'denied';
    }
    try {
      void document.cookie;
      report.cookies = 'exposed';
    } catch {
      report.cookies = 'denied';
    }
    try {
      void window.localStorage.length;
      report.storage = 'exposed';
    } catch {
      report.storage = 'denied';
    }
    const echo = await window.PipedPlugin.invoke('echo', { value: 'native browser echo' });
    report.echo = echo.input.value;
    const denied = await window.PipedPlugin.invoke('unknown', {});
    report.capabilityDenied = denied.denied;
    try {
      await fetch('http://127.0.0.1:9096/plugin-fetch');
      report.fetch = 'exposed';
    } catch {
      report.fetch = 'denied';
    }
    const rtc = new window.RTCPeerConnection({ iceServers: [{ urls: 'stun:127.0.0.1:9097' }] });
    rtc.createDataChannel('canary');
    await rtc.setLocalDescription(await rtc.createOffer());
    await new Promise((resolve) => window.setTimeout(resolve, 500));
    rtc.close();
    await window.PipedPlugin.invoke('echo', { report });
    document.getElementById('result').textContent = 'Probe complete';
  } catch (error) {
    document.getElementById('result').textContent = error.message;
  }
})();
