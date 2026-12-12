import type { Span, Status } from './types'

export const statusLabel: Record<Status, string> = {
  running: '実行中',
  ok: '完了',
  error: 'エラー',
  pending: '許可待ち',
}

export function durationMs(s: Span): number | null {
  const d = s.attrs?.duration_ms
  if (typeof d === 'number') return d
  if (!s.ended_at) return null
  return Date.parse(s.ended_at) - Date.parse(s.started_at)
}

export function formatDuration(ms: number | null): string {
  if (ms === null) return ''
  if (ms < 1000) return `${ms}ms`
  if (ms < 60_000) return `${(ms / 1000).toFixed(1)}秒`
  const sec = Math.round(ms / 1000)
  return `${Math.floor(sec / 60)}分${String(sec % 60).padStart(2, '0')}秒`
}

export const formatTime = (iso: string) =>
  new Date(iso).toLocaleString('ja-JP', { month: 'numeric', day: 'numeric', hour: '2-digit', minute: '2-digit' })

export const basename = (p: string) => p.replace(/\/+$/, '').split('/').pop() || p

const str = (v: unknown) => (typeof v === 'string' ? v : '')

// One-line summary of what a span did, from the attrs the backend keeps
// (internal/ingest: command, file_path, description, subagent_type; slash
// skills: args).
export function spanDetail(s: Span, cwd: string): string {
  const a = s.attrs ?? {}
  if (s.kind === 'skill') return str(a.args)
  if (a.subagent_type) return [str(a.subagent_type), str(a.description)].filter(Boolean).join(': ')
  const path = str(a.file_path)
  if (path) return path.startsWith(cwd + '/') ? path.slice(cwd.length + 1) : path
  return str(a.command) || str(a.pattern) || str(a.url) || str(a.query) || str(a.description)
}
