import { NextResponse } from 'next/server';

// 仅允许在 Route Handler（服务端）中引用本文件，避免 API Key 进入客户端 bundle。
const BACKEND_URL = (process.env.TM_BACKEND_URL ?? 'http://localhost:8888').replace(
  /\/+$/,
  '',
);
const API_KEY = process.env.TM_API_KEY?.trim() ?? '';
const READ_KEY = process.env.TM_READ_KEY?.trim() || API_KEY;

type TokenKind = 'read' | 'write';

function authorization(kind: TokenKind): Record<string, string> {
  const token = kind === 'read' ? READ_KEY : API_KEY;
  return token ? { Authorization: `Bearer ${token}` } : {};
}

export async function backendFetch(
  pathWithQuery: string,
  init: {
    method?: string;
    body?: BodyInit;
    headers?: HeadersInit;
    token?: TokenKind;
    signal?: AbortSignal;
  } = {},
): Promise<Response> {
  const { method = 'GET', body, headers, token = 'read', signal } = init;
  const merged = new Headers(headers);
  if (body && !merged.has('content-type')) {
    merged.set('Content-Type', 'application/json');
  }
  for (const [name, value] of Object.entries(authorization(token))) {
    merged.set(name, value);
  }
  return fetch(`${BACKEND_URL}/api/v1${pathWithQuery}`, {
    method,
    body,
    headers: merged,
    cache: 'no-store',
    signal,
  });
}

export function passthrough(res: Response, streaming = false): NextResponse {
  const headers = new Headers();
  const contentType = res.headers.get('content-type');
  if (contentType) headers.set('content-type', contentType);
  const cacheControl = res.headers.get('cache-control');
  if (cacheControl) headers.set('cache-control', cacheControl);
  if (streaming) headers.set('x-accel-buffering', 'no');
  return new NextResponse(res.body, { status: res.status, headers });
}

export function proxyError(error: unknown): NextResponse {
  if (error instanceof Error && error.name === 'AbortError') {
    return new NextResponse(null, { status: 499 });
  }
  return NextResponse.json(
    {
      error: {
        code: 'backend_unavailable',
        message: '无法连接 Time Machine 后端，请确认后端已启动',
      },
    },
    { status: 502 },
  );
}
