import { NextRequest, NextResponse } from 'next/server';
import { backendFetch, proxyError } from '@/lib/server-backend';

export async function POST(
  req: NextRequest,
  ctx: { params: Promise<{ id: string }> },
) {
  const { id } = await ctx.params;
  const body = await req.text();

  try {
    const res = await backendFetch(`/runs/${encodeURIComponent(id)}/fork`, {
      method: 'POST',
      body,
      token: 'write',
    });
    const headers = new Headers();
    const contentType = res.headers.get('content-type');
    if (contentType) headers.set('content-type', contentType);
    const replay = res.headers.get('idempotent-replay');
    if (replay) headers.set('idempotent-replay', replay);
    return new NextResponse(res.body, { status: res.status, headers });
  } catch (error) {
    return proxyError(error);
  }
}
