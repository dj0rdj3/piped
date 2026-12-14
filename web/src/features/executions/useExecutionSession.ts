import type {
  ExecutionProps,
  APIClient,
  Run,
  HostKey,
  RunView,
  OutputBuffer,
  ErrorDetails,
} from '../../lib/contracts.d.ts';
import { computed, nextTick, onMounted, onUnmounted, ref } from 'vue';
import { createExecutionPoller } from './execution-poller.ts';
import {
  createOutputBuffer,
  historyCursor,
  expandOutputHistory,
  prependOutputPage,
  readTerminalOutput,
  appendHistoryPage,
  releaseInactiveOutput,
} from './execution-output.ts';
import { createExecutionStream } from './execution-stream.ts';
import { createTerminalViewport } from './terminal-viewport.ts';
import { createBackdropDismissal } from '../../lib/dialog-backdrop.ts';

function activeSequentialHost(run?: Run | null) {
  return run?.execution_mode === 'sequential' && !run.finished_at
    ? run.hosts.find((target) =>
        ['connecting', 'awaiting_approval', 'running'].includes(target.status),
      )
    : undefined;
}

export function useExecutionSession(
  props: ExecutionProps,
  emit: (event: 'close' | 'selection' | 'signed-out', ...args: unknown[]) => void,
  api: APIClient,
  window: Window,
) {
  const runs = ref<Run[]>([]);
  const run = ref<Run | null>(props.initialRun || null);
  const runID = ref(props.initialRun?.id || props.initialRunId || '');
  const hostID = ref<string>(props.initialHostId || props.initialRun?.hosts[0]?.host_id || '');
  const keys = ref<HostKey[]>([]);
  const approval = ref<HostKey | null>(null);
  const error = ref('');
  const loading = ref(true);
  const busy = ref(false);
  const inputBusy = ref(false);
  let inputRequest = 0;
  let actionRequest = 0;
  const input = ref('');
  const output = ref('');
  const terminalComponent = ref<{
    element: HTMLElement;
    capturePosition?(): { top: number; rows: number };
    measureRows?(text: string): number;
    restorePosition?(
      previous: { top: number; rows: number },
      fullRows: number,
      forward: boolean,
    ): void;
  } | null>(null);
  const terminal = computed(() => terminalComponent.value?.element);
  const dialog = ref<HTMLDialogElement | null>(null);
  const backdrop = createBackdropDismissal(() => emit('close'));
  const hasEarlierOutput = ref(false);
  const hasLaterOutput = ref(false);
  const followingOutput = ref(true);
  const historyPhase = ref<'idle' | 'waiting' | 'loading'>('idle');
  const historyLoading = computed(() => historyPhase.value === 'loading');
  let historyRequest = 0;
  const buffers = new Map<string, OutputBuffer>();
  const runDetails = new Map<string, Run>();
  const runHosts = new Map<string, string>();
  const outputLoading = ref(false);
  const seenKeys = new Set();
  const controller = new AbortController();
  let mounted = true;
  let catchingUp = false;
  const connection = createExecutionStream({
    window,
    alive: () => mounted,
    onOpen() {
      if (historyPhase.value === 'waiting') {
        historyPhase.value = 'idle';
        void loadOlderOutput();
      }
    },
    onState(result) {
      if (applyRunState(result)) {
        void poller.refresh({ history: false });
      }
    },
    onAuthError: () => emit('signed-out'),
    refresh: (options) => void poller.refresh(options),
    display: displayOutput,
  });
  const streamConnected = connection.connected;
  const viewport = createTerminalViewport({
    element: () => terminal.value,
    nextTick,
    onFollowing: (following) => (followingOutput.value = following),
  });
  const host = computed(() => run.value?.hosts.find((item) => item.host_id === hostID.value));
  const interactive = computed(() => host.value?.status === 'running');
  const cancellable = computed(() =>
    ['queued', 'connecting', 'awaiting_approval', 'running'].includes(host.value?.status || ''),
  );
  const pending = computed(() => keys.value.find((key) => key.host_id === hostID.value));
  const statusLabels: Record<string, string> = {
    queued: 'Queued',
    connecting: 'Connecting',
    awaiting_approval: 'Awaiting host key',
    running: 'Running',
    succeeded: 'Succeeded',
    failed: 'Failed',
    interrupted: 'Interrupted',
    cancelled: 'Cancelled',
    skipped: 'Skipped',
  };
  const poller = createExecutionPoller({
    load: poll,
    onError: reportPollError,
    onSettled() {
      loading.value = false;
      outputLoading.value = false;
    },
    delay: () =>
      connection.current ? 10000 : catchingUp ? 0 : run.value?.finished_at ? 3000 : 750,
  });
  onMounted(() => {
    dialog.value!.showModal();
    void poller.refresh();
  });
  onUnmounted(() => {
    mounted = false;
    actionRequest++;
    input.value = '';
    connection.stop();
    poller.stop();
    buffers.clear();
    runDetails.clear();
    runHosts.clear();
    void viewport.activate(null);
    controller.abort();
  });
  function selectRun() {
    run.value = runDetails.get(runID.value) || null;
    hostID.value =
      activeSequentialHost(run.value)?.host_id ||
      runHosts.get(runID.value) ||
      run.value?.hosts[0]?.host_id ||
      '';
    keys.value = [];
    approval.value = null;
    selectHost();
  }
  function selectHost() {
    activateHost();
    emitSelection();
    void poller.refresh({ history: false });
  }
  function activateHost() {
    actionRequest++;
    busy.value = false;
    connection.stop();
    input.value = '';
    inputBusy.value = false;
    inputRequest++;
    error.value = '';
    catchingUp = false;
    const buffer = selectedBuffer();
    void viewport.activate(buffer);
    if (hostID.value) {
      runHosts.set(runID.value, hostID.value);
    }
    output.value = buffer?.history?.text ?? buffer?.text ?? '';
    hasEarlierOutput.value = buffer?.history?.hasEarlier ?? buffer?.hasEarlier ?? false;
    hasLaterOutput.value = buffer?.history?.hasLater ?? false;
    historyPhase.value = 'idle';
    historyRequest++;
    outputLoading.value = !buffer?.loaded;
  }
  function selectedBuffer() {
    if (!runID.value || !hostID.value) {
      return null;
    }
    const identity = `${runID.value}/${hostID.value}`;
    if (!buffers.has(identity)) {
      buffers.set(identity, createOutputBuffer());
    }
    const buffer = buffers.get(identity)!;
    buffers.delete(identity);
    buffers.set(identity, buffer);
    releaseInactiveOutput(buffers, buffer);
    return buffer;
  }
  function emitSelection() {
    emit('selection', { runID: runID.value, hostID: hostID.value });
  }
  async function poll({ history = true }: { history?: boolean }, signal: AbortSignal) {
    catchingUp = false;
    // A known selection does not need to wait for the history-list request.
    const [listing, detail] = await Promise.all([
      history ? api(`/jobs/${props.job.id}/runs`, { signal }) : null,
      runID.value && !connection.current ? api(`/runs/${runID.value}`, { signal }) : null,
    ]);
    if (signal.aborted) {
      return;
    }
    if (listing) {
      runs.value = listing.runs;
    }
    if (!runID.value && runs.value.length) {
      runID.value = runs.value[0].id;
    }
    if (!runID.value) {
      return;
    }
    if (connection.current && connection.key === `${runID.value}/${hostID.value}`) {
      return;
    }
    const result = detail || (await api(`/runs/${runID.value}`, { signal }));
    if (signal.aborted) {
      return;
    }
    applyRunState(result);
    if (!signal.aborted) {
      await readOutput(signal);
    }
  }
  function applyRunState(result: RunView) {
    const previousActive = activeSequentialHost(runDetails.get(runID.value));
    const active = activeSequentialHost(result.run);
    const followActive =
      active && active.host_id !== previousActive?.host_id && active.host_id !== hostID.value;
    run.value = result.run;
    runDetails.delete(runID.value);
    runDetails.set(runID.value, result.run);
    while (runDetails.size > 8) {
      runDetails.delete(runDetails.keys().next().value!);
    }
    runs.value = runs.value.map((item) =>
      item.id === result.run.id ? { ...item, ...result.run } : item,
    );
    keys.value = result.host_keys;
    if (
      approval.value &&
      !keys.value.some(
        (key) =>
          key.host_id === approval.value!.host_id &&
          key.fingerprint === approval.value!.fingerprint,
      )
    ) {
      approval.value = null;
    }
    if (!run.value.hosts.some((target) => target.host_id === hostID.value)) {
      hostID.value = run.value.hosts[0]?.host_id || '';
    }
    if (followActive) {
      hostID.value = active.host_id;
      activateHost();
    }
    emitSelection();
    for (const key of keys.value) {
      const identity = `${runID.value}/${key.host_id}/${key.fingerprint}`;
      if (!seenKeys.has(identity) && !approval.value) {
        seenKeys.add(identity);
        approval.value = key;
      }
    }
    return followActive;
  }
  function reportPollError(caught: unknown) {
    const err = caught as ErrorDetails;

    if (!mounted) {
      return;
    }
    if (err.status === 404 && runID.value) {
      runID.value = runs.value.find((item) => item.id !== runID.value)?.id || '';
      // Let this refresh finish before starting the replacement selection.
      window.queueMicrotask(selectRun);
    } else {
      error.value = err.message;
    }
    if (err.status === 401) {
      emit('signed-out');
    }
  }
  async function readOutput(signal: AbortSignal) {
    if (!hostID.value) {
      return;
    }
    const identity = `${runID.value}/${hostID.value}`;
    const buffer = selectedBuffer()!;
    void viewport.activate(buffer);
    if (connection.current && connection.key === identity) {
      return;
    }
    const more = await readTerminalOutput(
      buffer,
      `/runs/${runID.value}/hosts/${hostID.value}/output`,
      api,
      signal,
      () => displayOutput(buffer),
    );
    if (signal.aborted || !mounted || identity !== `${runID.value}/${hostID.value}`) {
      return;
    }
    catchingUp = more;
    if (!catchingUp && run.value!.finished_at) {
      buffer.complete = true;
    }
    if (!catchingUp && !connection.waiting && (!run.value!.finished_at || buffer.hasEarlier)) {
      openStream(identity, buffer);
    }
  }
  async function displayOutput(buffer: OutputBuffer) {
    if (buffers.get(`${runID.value}/${hostID.value}`) !== buffer) {
      return;
    }
    output.value = buffer.history?.text ?? buffer.text;
    hasEarlierOutput.value = buffer.history?.hasEarlier ?? buffer.hasEarlier;
    hasLaterOutput.value = buffer.history?.hasLater ?? false;
    outputLoading.value = false;
    await viewport.rendered(buffer);
  }
  function openStream(identity: string, buffer: OutputBuffer) {
    const url = new URL(
      `/api/runs/${runID.value}/hosts/${hostID.value}/terminal`,
      window.location.origin,
    );
    url.protocol = url.protocol === 'https:' ? 'wss:' : 'ws:';
    url.searchParams.set('after', String(buffer.after));
    connection.open(url.href, identity, buffer);
  }
  async function loadOlderOutput() {
    const identity = `${runID.value}/${hostID.value}`;
    const buffer = buffers.get(identity);
    if (historyLoading.value || !buffer?.loaded || !hasEarlierOutput.value) {
      return;
    }
    if (!connection.current?.connected) {
      historyPhase.value = 'waiting';
      return;
    }
    const cursor = historyCursor(buffer);
    if (!cursor) {
      return;
    }
    const currentRequest = ++historyRequest;
    const history = expandOutputHistory(buffer);
    viewport.pause();
    output.value = history.text;
    historyPhase.value = 'loading';
    error.value = '';
    try {
      const page = await connection.current.loadHistory(cursor.before, cursor.offset);
      if (
        !mounted ||
        currentRequest !== historyRequest ||
        identity !== `${runID.value}/${hostID.value}`
      ) {
        return;
      }
      const previousHeight = terminal.value?.scrollHeight || 0;
      const previousTop = terminal.value?.scrollTop || 0;
      const anchor = terminalComponent.value?.capturePosition?.();
      let fullRows: number | undefined;
      output.value = prependOutputPage(buffer, page, (text) => {
        fullRows = terminalComponent.value?.measureRows?.(text);
      });
      hasEarlierOutput.value = buffer.history!.hasEarlier;
      hasLaterOutput.value = buffer.history!.hasLater;
      await nextTick();
      if (mounted && currentRequest === historyRequest && terminal.value) {
        if (anchor && fullRows !== undefined) {
          terminalComponent.value?.restorePosition?.(anchor, fullRows, false);
        } else {
          terminal.value.scrollTop = previousTop + terminal.value.scrollHeight - previousHeight;
        }
      }
    } catch (caught) {
      const err = caught as import('../../lib/contracts.d.ts').ErrorDetails;
      if (mounted && currentRequest === historyRequest) {
        error.value = err.message;
      }
    } finally {
      if (mounted && currentRequest === historyRequest) {
        historyPhase.value = 'idle';
      }
    }
  }
  async function loadNewerOutput() {
    const identity = `${runID.value}/${hostID.value}`;
    const buffer = buffers.get(identity);
    const history = buffer?.history;
    const after = history?.chunks.at(-1)?.id;
    if (historyPhase.value !== 'idle' || !history?.hasLater || !after) {
      return;
    }
    const currentRequest = ++historyRequest;
    historyPhase.value = 'loading';
    error.value = '';
    viewport.pause();
    try {
      const page = await api(`/runs/${runID.value}/hosts/${hostID.value}/output?after=${after}`);
      if (
        !mounted ||
        currentRequest !== historyRequest ||
        identity !== `${runID.value}/${hostID.value}`
      ) {
        return;
      }
      if (!page.chunks.length) {
        throw new Error('Newer output is temporarily unavailable. Scroll down to retry.');
      }
      const anchor = terminalComponent.value?.capturePosition?.();
      let fullRows: number | undefined;
      output.value = appendHistoryPage(buffer!, page, (text) => {
        fullRows = terminalComponent.value?.measureRows?.(text);
      });
      hasEarlierOutput.value = history.hasEarlier;
      hasLaterOutput.value = history.hasLater;
      await nextTick();
      if (mounted && currentRequest === historyRequest && anchor && fullRows !== undefined) {
        terminalComponent.value?.restorePosition?.(anchor, fullRows, true);
      }
    } catch (caught) {
      if (mounted && currentRequest === historyRequest) {
        reportPollError(caught);
      }
    } finally {
      if (mounted && currentRequest === historyRequest) {
        historyPhase.value = 'idle';
      }
    }
  }
  function onTerminalScroll() {
    if (!terminal.value) {
      return;
    }
    viewport.scroll();
    if (!followingOutput.value) {
      const buffer = buffers.get(`${runID.value}/${hostID.value}`);
      if (buffer?.loaded) {
        expandOutputHistory(buffer);
      }
    }
    if (terminal.value.scrollTop <= 80) {
      void loadOlderOutput();
    } else if (
      terminal.value.scrollHeight - terminal.value.scrollTop - terminal.value.clientHeight <=
      80
    ) {
      void loadNewerOutput();
    }
  }
  function pauseFollowing() {
    viewport.pause();
    const buffer = selectedBuffer();
    if (buffer?.loaded) {
      expandOutputHistory(buffer);
    }
  }
  function onTerminalKey(event: KeyboardEvent) {
    if (['ArrowUp', 'PageUp', 'Home'].includes(event.key)) {
      pauseFollowing();
    }
  }
  async function jumpToLatest() {
    historyRequest++;
    historyPhase.value = 'idle';
    const buffer = buffers.get(`${runID.value}/${hostID.value}`);
    if (!buffer) {
      return;
    }
    buffer.history = null;
    delete buffer.bookmark;
    hasLaterOutput.value = false;
    viewport.follow();
    output.value = buffer.text;
    hasEarlierOutput.value = buffer.hasEarlier;
    await viewport.rendered(buffer);
  }
  async function action(
    ...args:
      | [path: 'cancel', body?: Record<string, never>, targetHostID?: string]
      | [path: 'host-key', body: { fingerprint: string; accept: boolean }, targetHostID?: string]
  ) {
    if (busy.value || !mounted) {
      return false;
    }
    const currentRequest = ++actionRequest;
    busy.value = true;
    error.value = '';
    try {
      const targetHostID = args[2] ?? hostID.value;
      if (args[0] === 'host-key') {
        await api(`/runs/${runID.value}/hosts/${targetHostID}/host-key`, {
          method: 'POST',
          body: args[1],
          signal: controller.signal,
        });
      } else {
        await api(`/runs/${runID.value}/hosts/${targetHostID}/cancel`, {
          method: 'POST',
          body: args[1] || {},
          signal: controller.signal,
        });
      }
      return mounted && currentRequest === actionRequest;
    } catch (caught) {
      const err = caught as import('../../lib/contracts.d.ts').ErrorDetails;
      if (mounted && currentRequest === actionRequest) {
        error.value = err.message;
        if (err.status === 401) {
          emit('signed-out');
        }
      }
      return false;
    } finally {
      if (mounted && currentRequest === actionRequest) {
        busy.value = false;
      }
    }
  }

  async function send(data: string) {
    if (inputBusy.value || !interactive.value) {
      return;
    }
    const identity = `${runID.value}/${hostID.value}`;
    const currentRequest = ++inputRequest;
    const draft = input.value;
    inputBusy.value = true;
    error.value = '';
    try {
      if (connection.current?.connected) {
        await connection.current.sendInput(data);
      } else {
        await api(`/runs/${runID.value}/hosts/${hostID.value}/input`, {
          method: 'POST',
          body: { data },
          signal: controller.signal,
        });
      }
      if (
        currentRequest === inputRequest &&
        identity === `${runID.value}/${hostID.value}` &&
        input.value === draft
      ) {
        input.value = '';
      }
    } catch (caught) {
      const err = caught as import('../../lib/contracts.d.ts').ErrorDetails;
      if (
        mounted &&
        currentRequest === inputRequest &&
        identity === `${runID.value}/${hostID.value}`
      ) {
        error.value = err.message;
        if (err.status === 401) {
          emit('signed-out');
        }
      }
    } finally {
      if (currentRequest === inputRequest) {
        inputBusy.value = false;
      }
    }
  }
  async function decide(accept: boolean) {
    const key = approval.value;
    if (!key) {
      return;
    }
    const saved = await action('host-key', { fingerprint: key.fingerprint, accept }, key.host_id);
    if (saved && approval.value === key) {
      approval.value = null;
    }
  }
  return {
    runs,
    run,
    runID,
    hostID,
    approval,
    error,
    loading,
    busy,
    inputBusy,
    input,
    output,
    terminalComponent,
    terminal,
    dialog,
    backdrop,
    followingOutput,
    outputLoading,
    streamConnected,
    host,
    interactive,
    cancellable,
    pending,
    statusLabels,
    selectRun,
    selectHost,
    onTerminalScroll,
    pauseFollowing,
    onTerminalKey,
    jumpToLatest,
    action,
    send,
    decide,
    loadOlderOutput,
    applyRunState,
    readOutput,
    keys,
    historyLoading,
    hasEarlierOutput,
    hasLaterOutput,
    loadNewerOutput,
  };
}
