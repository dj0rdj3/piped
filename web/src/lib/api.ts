import type { APIResponse, RequestOptions, PluginPackage } from './contracts.d.ts';
export class ApiError extends Error {
  status: number;
  constructor(message: string, status: number) {
    super(message);
    this.status = status;
  }
}

export function api(
  path: `/plugins/${string}/configurations`,
  options: RequestOptions & { method: 'POST' },
): Promise<PluginPackage>;
export function api<P extends string>(path: P, options?: RequestOptions): Promise<APIResponse<P>>;
export async function api(
  path: string,
  { method = 'GET', body, signal }: RequestOptions = {},
): Promise<unknown> {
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
    throw new ApiError('Could not reach the server. Check your connection and try again.', 0);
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
          'The server returned an unreadable response. Please try again.',
          response.status,
        );
      }
    }
  }
  if (!response.ok) {
    throw new ApiError(
      payload?.error || 'The request could not be completed. Please try again.',
      response.status,
    );
  }
  return payload;
}
