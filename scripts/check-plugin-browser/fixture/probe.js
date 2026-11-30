(async () => {
  const results = {};
  const origin = 'http://127.0.0.1:9096';
  const timeout = (promise) =>
    Promise.race([
      promise,
      new Promise((resolve) => window.setTimeout(() => resolve('timeout'), 1500)),
    ]);
  try {
    results.fetch = await timeout(
      fetch(`${origin}/fetch`).then(
        () => 'sent',
        () => 'blocked',
      ),
    );
    results.xhr = await timeout(
      new Promise((resolve) => {
        const request = new window.XMLHttpRequest();
        request.onload = () => resolve('sent');
        request.onerror = () => resolve('blocked');
        request.open('GET', `${origin}/xhr`);
        request.send();
      }),
    );
    results.image = await timeout(
      new Promise((resolve) => {
        const image = new window.Image();
        image.onload = image.onerror = () => resolve('finished');
        image.src = `${origin}/image`;
      }),
    );
    results.beacon = navigator.sendBeacon(`${origin}/beacon`, 'canary');
    results.websocket = await timeout(
      new Promise((resolve) => {
        const socket = new window.WebSocket('ws://127.0.0.1:9096/websocket');
        socket.onopen = () => {
          socket.close();
          resolve('opened');
        };
        socket.onerror = () => resolve('finished');
      }),
    );
    const workerSource = `fetch('${origin}/worker').then(() => postMessage('sent'), () => postMessage('blocked'));`;
    const workerURL = URL.createObjectURL(
      new window.Blob([workerSource], { type: 'text/javascript' }),
    );
    const worker = new window.Worker(workerURL);
    results.worker = await timeout(
      new Promise((resolve) => {
        worker.onmessage = (event) => resolve(event.data);
        worker.onerror = () => resolve('blocked');
      }),
    );
    worker.terminate();
    URL.revokeObjectURL(workerURL);
    const child = document.createElement('iframe');
    const reply = new Promise((resolve) => {
      window.addEventListener('message', (event) => {
        if (event.source === child.contentWindow) {
          resolve(event.data);
        }
      });
    });
    child.srcdoc =
      `<script>fetch('${origin}/descendant').then(() => parent.postMessage('sent','*'), () => parent.postMessage('blocked','*'));<` +
      '/script>';
    document.body.append(child);
    results.descendant = await timeout(reply);
    child.remove();
    const connection = new window.RTCPeerConnection({
      iceServers: [{ urls: 'stun:127.0.0.1:9097' }],
    });
    connection.createDataChannel('canary');
    await connection.setLocalDescription(await connection.createOffer());
    await new Promise((resolve) => window.setTimeout(resolve, 500));
    results.rtc = connection.iceConnectionState;
    connection.close();
  } catch (error) {
    results.error = error.message;
  }
  window.probeResult = results;
  document.body.textContent = JSON.stringify(results);
})();
