import { NextRequest } from 'next/server';
import { backendFetch, passthrough, proxyError } from '@/lib/server-backend';

export async function POST(req: NextRequest) {
  const body = await req.text();
  try {
    // demo 是写操作，必须用服务端 API Key，不能暴露给浏览器。
    const res = await backendFetch('/demo/runs', {
      method: 'POST',
      body,
      token: 'write',
    });
    return passthrough(res);
  } catch (error) {
    return proxyError(error);
  }
}
