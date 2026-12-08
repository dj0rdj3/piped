// Store only public selection IDs. Terminal contents, input drafts, credentials,
// and session tokens never enter browser persistence.
function validID(value: unknown): value is string {
  return typeof value === 'string' && /^[a-f0-9]{32}$/.test(value);
}

export function readExecutionView(browser: Pick<Window, 'localStorage'>, userID: number) {
  try {
    const view = JSON.parse(
      browser.localStorage.getItem(`piped.execution-view.${userID}`) || 'null',
    );
    if (!validID(view?.jobID)) {
      return null;
    }
    return {
      jobID: view.jobID,
      runID: validID(view.runID) ? view.runID : '',
      hostID: validID(view.hostID) ? view.hostID : '',
    };
  } catch {
    return null;
  }
}

export function writeExecutionView(
  browser: Pick<Window, 'localStorage'>,
  userID: number,
  view: import('../../lib/contracts.d.ts').ExecutionSelection | null,
) {
  try {
    const key = `piped.execution-view.${userID}`;
    if (!view || !validID(view.jobID)) {
      browser.localStorage.removeItem(key);
      return;
    }
    const serialized = JSON.stringify({
      jobID: view.jobID,
      runID: validID(view.runID) ? view.runID : '',
      hostID: validID(view.hostID) ? view.hostID : '',
    });
    if (browser.localStorage.getItem(key) !== serialized) {
      browser.localStorage.setItem(key, serialized);
    }
  } catch {
    // Browser privacy settings may disable storage; execution still works.
  }
}
