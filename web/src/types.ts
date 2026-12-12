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

// GET /api/projects and GET /api/coverage (docs/api.md).

export interface VersionRef {
  id: number
  hash: string
  git_commit: string
  captured_at: string
  last_seen_at: string
}

export interface Project {
  cwd: string
  sessions: number
  last_session_at: string | null
  version: VersionRef | null
}

export type DefKind = 'agent' | 'skill' | 'command'
export type Scope = 'project' | 'user' | 'plugin'

export interface CoverageItem {
  kind: DefKind
  scope: Scope
  name: string
  plugin?: string
  path: string
  description?: string
  model_invocable: boolean
  user_invocable: boolean
  counts: { total: number; slash: number; model: number }
  last_invoked_at: string | null
}

export interface Unmatched {
  kind: 'agent' | 'skill'
  name: string
  count: number
  sessions: number
  last_invoked_at: string
}

export interface Coverage {
  cwd: string
  since: string | null
  sessions: number
  version: VersionRef | null
  scanned_now: boolean
  inventory_error?: string
  hash: string
  git_commit: string
  items: CoverageItem[]
  never_invoked: CoverageItem[]
  undefined_invoked: Unmatched[]
  builtin_invoked: Unmatched[]
}

// GET /api/sessions/:id/verdicts (docs/api.md).

export type Result = 'pass' | 'fail' | 'unknown'

export interface Verdict {
  turn_id: string
  rule: string
  result: Result
  evidence_span_ids: string[]
  message: string
}

export interface RulesError {
  line: number // 0: the file could not be read
  message: string
}

export interface Verdicts {
  rules_path: string // "" when the session has no cwd
  rules_found: boolean
  rule_count: number
  errors: RulesError[]
  verdicts: Verdict[]
}

// GET /api/versions and GET /api/compare (docs/api.md).

export interface VersionStats extends VersionRef {
  sessions: number
  turns: number
}

export interface CompareSide extends VersionRef {
  sessions: number
  turns: number
  tool_calls: number
  tools_per_turn_mean: number | null // null: the version has no turns
  tools_per_turn_median: number | null
}

export interface FileChange {
  change: 'added' | 'removed' | 'changed'
  kind: string
  scope: Scope
  plugin?: string
  path: string
  name: string
  hash_a?: string
  hash_b?: string
  description_a?: string
  description_b?: string
  version_a?: string
  version_b?: string
}

export type Presence = 'defined' | 'builtin' | 'undefined' | 'absent'

export interface Invocations {
  presence: Presence
  count: number
  turns: number // turns that invoked it at least once
  slash_turns: number
  model_turns: number
  rate: number | null // turns / the version's turns; null: no turns
  slash_rate: number | null
  model_rate: number | null
}

export interface InvocationRow {
  kind: string // agent / skill / command
  name: string
  scope?: Scope
  description?: string
  a: Invocations
  b: Invocations
}

export interface Tally {
  pass: number
  fail: number
  unknown: number
  pass_rate: number | null // pass / (pass + fail)
}

export interface RuleRow {
  rule: string
  a: Tally
  b: Tally
}

export interface Comparison {
  cwd: string
  a: CompareSide
  b: CompareSide
  rules_path: string
  rules_found: boolean
  rule_errors: RulesError[]
  files: FileChange[]
  invocations: InvocationRow[]
  rules: RuleRow[]
}
