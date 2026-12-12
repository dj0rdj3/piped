import type {
  APIPath,
  APIResponse,
  MutationMethod,
  ReadOptions,
  ValidPath,
  WriteOptions,
} from './api-contracts.d.ts';
export class ApiError extends Error {
  status: number;
  code: string;
  constructor(message: string, status: number, code = 'http_error') {
    super(message);
    this.status = status;
    this.code = code;
  }
}

export function api<const P extends APIPath<'GET'>>(
  path: P & ValidPath<P, 'GET'>,
  options?: ReadOptions,
): Promise<APIResponse<P>>;
export function api<const P extends APIPath<MutationMethod>, const M extends MutationMethod>(
  path: P & ValidPath<P, M>,
  options: { method: M } & WriteOptions<P, NoInfer<M>>,
): Promise<APIResponse<P, M>>;
export async function api(
  path: string,
  { method = 'GET', body, signal }: { method?: string; body?: unknown; signal?: AbortSignal } = {},
): Promise<unknown> {
  // Leave room for the server's 15-second budget, but also bound stalled proxies
  // and response bodies. Aborting a write never means it was rolled back.
  const controller = new AbortController();
  const cancel = () => controller.abort(signal?.reason);
  if (signal?.aborted) {
    cancel();
  } else {
    signal?.addEventListener('abort', cancel, { once: true });
  }
  let expired = false;
  const timer = setTimeout(() => {
    expired = true;
    controller.abort();
  }, 20000);
  const uncertain =
    method === 'GET'
      ? ''
      : ' The request may have completed. Check the current state before trying again.';
  try {
    return await request(path, method, body, controller.signal);
  } catch (error) {
    if (signal?.aborted) {
      throw error;
    }
    if (expired) {
      throw new ApiError(`The request timed out.${uncertain}`, 0, 'request_timeout');
    }
    throw error;
  } finally {
    clearTimeout(timer);
    signal?.removeEventListener('abort', cancel);
  }
}

async function request(path: string, method: string, body: unknown, signal: AbortSignal) {
  let response;
  try {
    response = await fetch(`/api${path}`, {
      method,
      signal,
      credentials: 'same-origin',
      headers: {
        'X-Piped-Request': '1',
        ...(body !== undefined ? { 'Content-Type': 'application/json' } : {}),
      },
      body: body !== undefined ? JSON.stringify(body) : undefined,
    });
  } catch (err) {
    if (signal?.aborted) {
      throw err;
    }
    throw new ApiError(
      method === 'GET'
        ? 'Could not reach the server. Check your connection and try again.'
        : 'Could not reach the server. The request may have completed. Check the current state before trying again.',
      0,
      'connection_failed',
    );
  }
  let payload = null;
  if (response.status !== 204) {
    try {
      payload = await response.json();
    } catch (error) {
      if (signal?.aborted) {
        throw error;
      }
      if (response.ok) {
        throw new ApiError(
          method === 'GET'
            ? 'The server returned an unreadable response. Please try again.'
            : 'The server returned an unreadable response. The request may have completed. Check the current state before trying again.',
          response.status,
          'invalid_response',
        );
      }
    }
  }
  if (!response.ok) {
    const code =
      typeof payload?.code === 'string' && /^[a-z][a-z0-9_]{0,63}$(?![\s\S])/.test(payload.code)
        ? payload.code
        : 'http_error';
    throw new ApiError(
      (payload?.error || 'The request could not be completed. Please try again.') +
        (code === 'http_error' ? '' : ` (${code})`),
      response.status,
      code,
    );
  }
  return payload;
}
