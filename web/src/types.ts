// Mirrors internal/model JSON tags and docs/api.md. Times are RFC 3339 strings.

export type SpanKind = 'agent' | 'skill' | 'tool'
export type Trigger = 'slash' | 'model'
export type Status = 'running' | 'ok' | 'error' | 'pending'

export interface Session {
  id: string
  cwd: string
  started_at: string
  ended_at?: string | null
  harness_version_id?: number
}

export interface SessionSummary {
  id: string
  cwd: string
  started_at: string
  ended_at: string | null
  turn_count: number
  span_count: number
  last_event_at: string
  has_hooks: boolean // false: known only from its transcript (recorded before hooks)
}

export interface Turn {
  id: string
  session_id: string
  index: number
  prompt: string | null
  origin: 'human' | 'system'
  started_at: string
  ended_at?: string | null
  prompt_ids: string[]
}

export interface Span {
  id: string
  parent_id?: string
  session_id: string
  turn_id?: string
  kind: SpanKind
  name: string
  agent_id: string
  trigger?: Trigger
  started_at: string
  ended_at?: string | null
  status: Status
  attrs?: Record<string, unknown>
}

export interface SessionDetail {
  session: Session
  turns: Turn[]
  spans: Span[]
}

export interface Delta {
  session_id: string
  session: Session | null
  turns: Turn[] | null
  spans: Span[] | null
  reset?: boolean // the delta is the whole session: drop turns/spans not in it
}

export const mainSpanId = (sessionId: string) => `main:${sessionId}`
