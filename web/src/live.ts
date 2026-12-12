import type { Delta, Session, SessionDetail, Span, Turn } from './types'

// Live state of one session. Maps are keyed by id so a delta is a plain
// upsert: the server always sends whole Turn/Span objects. It deletes only
// by a reset delta, which carries the whole session.
export interface Live {
  session: Session
  turns: Map<string, Turn>
  spans: Map<string, Span>
}

export function fromSnapshot(snap: SessionDetail): Live {
  return {
    session: snap.session,
    turns: new Map(snap.turns.map((t) => [t.id, t])),
    spans: new Map(snap.spans.map((s) => [s.id, s])),
  }
}

// Returns a new Live (React state must not be mutated). Applying the same
// delta twice, or an older delta after a newer snapshot, converges once the
// later deltas arrive, because each one replaces whole objects.
export function applyDelta(live: Live, d: Delta): Live {
  if (d.reset) return fromSnapshot({ session: d.session ?? live.session, turns: d.turns ?? [], spans: d.spans ?? [] })
  const turns = d.turns?.length ? new Map(live.turns) : live.turns
  for (const t of d.turns ?? []) turns.set(t.id, t)
  const spans = d.spans?.length ? new Map(live.spans) : live.spans
  for (const s of d.spans ?? []) spans.set(s.id, s)
  return { session: d.session ?? live.session, turns, spans }
}
