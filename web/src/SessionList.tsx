import { basename, formatTime } from './format'
import type { SessionSummary } from './types'

interface Props {
  sessions: SessionSummary[] | null
  error: string | null
  selectedId: string | null
  onSelect: (id: string) => void
}

export default function SessionList({ sessions, error, selectedId, onSelect }: Props) {
  return (
    <nav className="session-list">
      <h1>hv</h1>
      {error ? <p className="notice error">hv サーバーに接続できません。`hv serve` が動いているか確認してください。</p> : null}
      {sessions?.length === 0 ? <p className="notice">セッションはまだありません。</p> : null}
      {sessions?.map((s) => (
        <button key={s.id} className={`session ${s.id === selectedId ? 'selected' : ''}`} onClick={() => onSelect(s.id)}>
          <div className="session-top">
            <span className="session-name" title={s.cwd}>
              {basename(s.cwd)}
            </span>
            {s.has_hooks ? null : (
              <span className="badge badge-history" title="hook を入れる前の記録。トランスクリプトから取り込みました">
                履歴
              </span>
            )}
            {s.ended_at ? null : <span className="live-dot" title="実行中" />}
          </div>
          <div className="session-meta">
            {formatTime(s.started_at)} · ターン {s.turn_count} · span {s.span_count}
          </div>
        </button>
      ))}
    </nav>
  )
}
