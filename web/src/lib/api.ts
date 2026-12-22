// Copyright 2026 buffmio
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

export interface ApiMeta {
  page?: number;
  page_size?: number;
  total?: number;
  total_pages?: number;
}

export interface ApiEnvelope<T> {
  data: T;
  meta?: ApiMeta;
}

export interface ApiErrorBody {
  code: string;
  message: string;
  details?: unknown;
}

export interface ApiErrorEnvelope {
  error: ApiErrorBody;
}

export class ApiError extends Error {
  readonly status: number;
  readonly code: string;
  readonly details?: unknown;

  constructor(status: number, code: string, message: string, details?: unknown) {
    super(message);
    this.name = 'ApiError';
    this.status = status;
    this.code = code;
    this.details = details;
  }
}

export interface ApiFetchOptions extends Omit<RequestInit, 'body'> {
  body?: BodyInit | null;
  json?: unknown;
  skipUnauthorizedHandler?: boolean;
}

type UnauthorizedListener = () => void;
const unauthorizedListeners = new Set<UnauthorizedListener>();

/** Register a global listener invoked when an API call responds with HTTP 401. */
export function onUnauthorized(listener: UnauthorizedListener): () => void {
  unauthorizedListeners.add(listener);
  return () => {
    unauthorizedListeners.delete(listener);
  };
}

function resolveApiPath(path: string): string {
  if (
    path.startsWith('http://') ||
    path.startsWith('https://') ||
    path.startsWith('/api/') ||
    path === '/api' ||
    path === '/healthz'
  ) {
    return path;
  }
  const normalized = path.startsWith('/') ? path : `/${path}`;
  return `/api/v1${normalized}`;
}

function isApiEnvelope(value: unknown): value is ApiEnvelope<unknown> {
  return typeof value === 'object' && value !== null && 'data' in value;
}

function isApiErrorEnvelope(value: unknown): value is ApiErrorEnvelope {
  if (typeof value !== 'object' || value === null || !('error' in value)) {
    return false;
  }
  const err = (value as { error?: unknown }).error;
  return typeof err === 'object' && err !== null && 'code' in err && 'message' in err;
}

/**
 * Perform a typed API request against the Cloudex backend, automatically attaching
 * session cookies, parsing standard `{ data, meta }` / `{ error }` envelopes,
 * and notifying 401 unauthorized listeners.
 */
export async function apiFetchWithMeta<T>(
  path: string,
  opts: ApiFetchOptions = {},
): Promise<{ data: T; meta?: ApiMeta }> {
  const { json, skipUnauthorizedHandler, headers: initHeaders, body, ...rest } = opts;
  const headers = new Headers(initHeaders);

  if (!headers.has('Accept')) {
    headers.set('Accept', 'application/json');
  }

  let finalBody = body;
  if (json !== undefined) {
    if (!headers.has('Content-Type')) {
      headers.set('Content-Type', 'application/json');
    }
    finalBody = JSON.stringify(json);
  }

  const response = await fetch(resolveApiPath(path), {
    ...rest,
    headers,
    body: finalBody,
    credentials: 'same-origin',
  });

  const rawText = await response.text();
  const hasBody = rawText.trim().length > 0;
  let parsed: unknown = undefined;
  let parseFailed = false;
  if (hasBody) {
    try {
      parsed = JSON.parse(rawText);
    } catch {
      parsed = undefined;
      parseFailed = true;
    }
  }

  if (!response.ok) {
    if (response.status === 401 && !skipUnauthorizedHandler) {
      unauthorizedListeners.forEach((listener) => listener());
    }

    if (isApiErrorEnvelope(parsed)) {
      throw new ApiError(
        response.status,
        parsed.error.code,
        parsed.error.message,
        parsed.error.details,
      );
    }

    throw new ApiError(
      response.status,
      `HTTP_${response.status}`,
      response.statusText || `请求失败 (${response.status})`,
    );
  }

  if (response.status === 204 || !hasBody) {
    return { data: undefined as T, meta: undefined };
  }

  if (parseFailed) {
    throw new ApiError(response.status, 'INVALID_JSON', '服务端返回了非预期的响应格式');
  }

  if (isApiEnvelope(parsed)) {
    return {
      data: parsed.data as T,
      meta: parsed.meta,
    };
  }

  return { data: parsed as T, meta: undefined };
}

/** Convenience wrapper around `apiFetchWithMeta` returning only the unwrapped `data` payload. */
export async function apiFetch<T>(path: string, opts: ApiFetchOptions = {}): Promise<T> {
  const result = await apiFetchWithMeta<T>(path, opts);
  return result.data;
}
