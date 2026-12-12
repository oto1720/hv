// ?mock=1: serves fixtures and replays the demo session's later spans on a
// clock that starts at page load, so live updates can be exercised without
// the backend. Both the snapshot and the deltas derive from the same clock.
import type { Source } from './api'
import { NotFoundError } from './api'
import type { Coverage, SessionDetail, SessionSummary, Span, Turn } from './types'
import coverage from './fixtures/coverage.json'
import sessions from './fixtures/sessions.json'
import demo from './fixtures/session-demo.json'
import old from './fixtures/session-old.json'

const details: Record<string, SessionDetail> = {
  [demo.session.id]: demo as SessionDetail,
  [old.session.id]: old as SessionDetail,
}
const replayed = demo as SessionDetail
const CUT = Date.parse('2026-12-12T10:27:08+09:00') // already happened at load
const SCALE = 0.5 // replay at 2x speed
const t0 = Date.now()

const offset = (iso: string) => Math.max(0, (Date.parse(iso) - CUT) * SCALE)

function spanAt(s: Span, elapsed: number): Span | null {
  if (offset(s.started_at) > elapsed) return null
  if (s.ended_at && offset(s.ended_at) <= elapsed) return s
  return { ...s, status: s.status === 'pending' ? 'pending' : 'running', ended_at: undefined }
}

function turnAt(t: Turn, elapsed: number): Turn | null {
  if (offset(t.started_at) > elapsed) return null
  return t.ended_at && offset(t.ended_at) > elapsed ? { ...t, ended_at: undefined } : t
}

function snapshotAt(elapsed: number): SessionDetail {
  return {
    session: replayed.session,
    turns: replayed.turns.flatMap((t) => turnAt(t, elapsed) ?? []),
    spans: replayed.spans.flatMap((s) => spanAt(s, elapsed) ?? []),
  }
}

const labCoverage = coverage as Coverage

export const mockSource: Source = {
  listSessions: async () => sessions as SessionSummary[],
  listProjects: async () => [{ cwd: labCoverage.cwd, sessions: labCoverage.sessions, last_session_at: '2026-12-12T01:30:00Z', version: labCoverage.version }],
  getCoverage: async (cwd, since) => ({ ...labCoverage, cwd, since }),
  getVerdicts: async () => ({ rules_path: '', rules_found: false, rule_count: 0, errors: [], verdicts: [] }),
  listVersions: async () => [],
  compare: async () => {
    throw new Error('モックにはバージョン比較のデータがありません')
  },
  async getSession(id) {
    if (id === replayed.session.id) return snapshotAt(Date.now() - t0)
    const d = details[id]
    if (!d) throw new NotFoundError(id)
    return d
  },
  subscribe(sessionId, h) {
    const timers: number[] = [setTimeout(h.onOpen, 0)]
    if (sessionId === null || sessionId === replayed.session.id) {
      const moments = new Set<number>()
      for (const s of replayed.spans) {
        moments.add(offset(s.started_at))
        if (s.ended_at) moments.add(offset(s.ended_at))
      }
      for (const t of replayed.turns) moments.add(offset(t.started_at))
      const now = Date.now() - t0
      for (const m of moments) {
        if (m <= now) continue
        timers.push(
          setTimeout(() => {
            const before = snapshotAt(m - 1)
            const after = snapshotAt(m)
            const changed = <T,>(xs: T[], ys: T[]) => xs.filter((x) => !ys.some((y) => JSON.stringify(y) === JSON.stringify(x)))
            h.onDelta({
              session_id: replayed.session.id,
              session: null,
              turns: changed(after.turns, before.turns),
              spans: changed(after.spans, before.spans),
            })
          }, m - now),
        )
      }
    }
    return () => timers.forEach(clearTimeout)
  },
}
