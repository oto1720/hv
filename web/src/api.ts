import type { Comparison, Coverage, Delta, Project, SessionDetail, SessionSummary, Verdicts, VersionStats } from './types'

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
  listProjects(): Promise<Project[]>
  // since: RFC 3339, null = every session.
  getCoverage(cwd: string, since: string | null): Promise<Coverage>
  getVerdicts(sessionId: string): Promise<Verdicts>
  listVersions(cwd: string): Promise<VersionStats[]>
  compare(cwd: string, a: number, b: number): Promise<Comparison>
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
  listProjects: () => getJSON<Project[] | null>('/api/projects').then((x) => x ?? []),
  getCoverage(cwd, since) {
    const q = new URLSearchParams({ cwd })
    if (since) q.set('since', since)
    return getJSON<Coverage>(`/api/coverage?${q}`)
  },
  getVerdicts: (id) =>
    getJSON<Verdicts>(`/api/sessions/${encodeURIComponent(id)}/verdicts`).then((v) => ({
      ...v,
      errors: v.errors ?? [],
      verdicts: (v.verdicts ?? []).map((x) => ({ ...x, evidence_span_ids: x.evidence_span_ids ?? [] })),
    })),
  listVersions: (cwd) => getJSON<VersionStats[] | null>(`/api/versions?${new URLSearchParams({ cwd })}`).then((x) => x ?? []),
  compare: (cwd, a, b) => getJSON<Comparison>(`/api/compare?${new URLSearchParams({ cwd, a: String(a), b: String(b) })}`),
}
