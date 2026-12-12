import type { Delta, SessionDetail, SessionSummary } from './types'

export class NotFoundError extends Error {}

export interface StreamHandlers {
  onOpen: () => void
  onDelta: (d: Delta) => void
}

// Source is the only boundary to the backend; the mock implements it too.
export interface Source {
  listSessions(): Promise<SessionSummary[]>
  getSession(id: string): Promise<SessionDetail>
  // sessionId null = every session. Returns an unsubscribe function.
  subscribe(sessionId: string | null, h: StreamHandlers): () => void
}

async function getJSON<T>(url: string): Promise<T> {
  const r = await fetch(url)
  if (r.status === 404) throw new NotFoundError(url)
  if (!r.ok) throw new Error(`HTTP ${r.status}: ${url}`)
  return r.json() as Promise<T>
}

// Go encodes nil slices as null; normalize here so the rest can trust arrays.
export const httpSource: Source = {
  listSessions: () => getJSON<SessionSummary[] | null>('/api/sessions').then((x) => x ?? []),
  getSession: (id) =>
    getJSON<SessionDetail>(`/api/sessions/${encodeURIComponent(id)}`).then((d) => ({
      session: d.session,
      turns: d.turns ?? [],
      spans: d.spans ?? [],
    })),
  subscribe(sessionId, h) {
    const url = sessionId ? `/api/stream?session=${encodeURIComponent(sessionId)}` : '/api/stream'
    const es = new EventSource(url)
    // onopen also fires after each automatic reconnect, so callers refetch
    // and recover whatever was sent while disconnected.
    es.onopen = h.onOpen
    es.addEventListener('delta', (e) => h.onDelta(JSON.parse((e as MessageEvent<string>).data) as Delta))
    return () => es.close()
  },
}
