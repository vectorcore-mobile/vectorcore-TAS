// One request to the management API. An error carries the server's text and status.
export async function api<T>(method: string, path: string, body?: unknown, ifMatch?: string): Promise<T> {
  const h: Record<string, string> = {};
  if (body !== undefined) h["Content-Type"] = "application/json";
  if (ifMatch) h["If-Match"] = ifMatch;
  const r = await fetch(path, { method, headers: h, body: body === undefined ? undefined : JSON.stringify(body) });
  if (r.status === 204) return undefined as T;
  const b = await r.json().catch(() => null);
  if (!r.ok) {
    const e = new Error(b?.detail ?? `Server answered ${r.status}`) as Error & { status: number };
    e.status = r.status;
    throw e;
  }
  return b as T;
}
