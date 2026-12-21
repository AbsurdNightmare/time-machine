import { NextRequest, NextResponse } from 'next/server';
import { backendFetch, passthrough, proxyError } from '@/lib/server-backend';

// 浏览器只访问同源 BFF；后端读接口的 TM_READ_KEY 永远不出现在客户端。
// 允许的路径只有：runs、runs/{id}、runs/{id}/{events|stream|fork-info}。
const READ_ACTIONS = new Set(['events', 'stream', 'fork-info']);
const SEGMENT = /^[A-Za-z0-9_-]+$/;

function allowed(parts: string[]): boolean {
  if (parts[0] !== 'runs' || parts.length < 1 || parts.length > 3) return false;
  if (parts.length === 1) return true;
  if (!SEGMENT.test(parts[1])) return false;
  if (parts.length === 2) return true;
  return READ_ACTIONS.has(parts[2]);
}

export async function GET(
  req: NextRequest,
  ctx: { params: Promise<{ path: string[] }> },
) {
  const { path } = await ctx.params;
  if (!allowed(path)) {
    return NextResponse.json(
      { error: { code: 'not_found', message: 'not found' } },
      { status: 404 },
    );
  }

  const suffix = path
    .slice(1)
    .map((part) => encodeURIComponent(part))
    .join('/');
  const target = `/${path[0]}${suffix ? `/${suffix}` : ''}${req.nextUrl.search}`;

  try {
    const res = await backendFetch(target, {
      headers: { Accept: req.headers.get('accept') ?? '*/*' },
      signal: req.signal,
    });
    return passthrough(res, path[2] === 'stream');
  } catch (error) {
    return proxyError(error);
  }
}
