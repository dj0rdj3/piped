export class ApiError extends Error {
  constructor(message, status) {
    super(message);
    this.status = status;
  }
}

export async function api(path, { method = 'GET', body, signal } = {}) {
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
