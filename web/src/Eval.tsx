import { useEffect, useRef, useState } from 'react'
import type { Source } from './api'
import { spanDetail } from './format'
import type { Live } from './live'
import type { SessionTab } from './route'
import type { Result, Span, Turn, Verdict, Verdicts } from './types'

export type VerdictState =
  | { kind: 'loading' }
  | { kind: 'ready'; data: Verdicts }
  | { kind: 'error'; message: string }

// Refetch at most this often while deltas stream in.
const DEBOUNCE_MS = 500

// Verdicts are computed by the server on each request (the rules file is
// read fresh). They are refetched when the live session changes (debounced),
// and at once when the judging tab opens or the window regains focus, the
// moments after the rules file was likely edited.
export function useVerdicts(source: Source, sessionId: string | null, live: Live | null, tab: SessionTab): VerdictState {
  const [state, setState] = useState<VerdictState>({ kind: 'loading' })
  const [focused, setFocused] = useState(0)
  const shown = useRef<string | null>(null)
  const lastLive = useRef<Live | null>(null)
  const gen = useRef(0)

  useEffect(() => {
    const onFocus = () => setFocused((n) => n + 1)
    window.addEventListener('focus', onFocus)
    return () => window.removeEventListener('focus', onFocus)
  }, [])

  useEffect(() => {
    if (!sessionId || !live || live.session.id !== sessionId) return
    const first = shown.current !== sessionId
    const delta = !first && lastLive.current !== live
    shown.current = sessionId
    lastLive.current = live
    if (first) setState({ kind: 'loading' })
    const mine = ++gen.current
    const timer = setTimeout(
      () =>
        source.getVerdicts(sessionId).then(
          (data) => mine === gen.current && setState({ kind: 'ready', data }),
          (e) => mine === gen.current && setState({ kind: 'error', message: String(e) }),
        ),
      delta ? DEBOUNCE_MS : 0,
    )
    return () => clearTimeout(timer)
  }, [source, sessionId, live, tab, focused])

  return state
}

export function failCount(state: VerdictState): number {
  return state.kind === 'ready' ? state.data.verdicts.filter((v) => v.result === 'fail').length : 0
}

const resultLabel: Record<Result, string> = { pass: '合格', fail: '違反', unknown: '不明' }

function truncate(s: string, n: number) {
  const line = s.split('\n')[0]
  return line.length > n ? `${line.slice(0, n)}…` : line
}

function spanLabel(s: Span | undefined, id: string, cwd: string) {
  if (!s) return id
  if (s.kind !== 'tool') return `${s.kind}:${s.name}`
  const d = spanDetail(s, cwd)
  return d ? `${s.name}(${truncate(d, 40)})` : s.name
}

function VerdictRow({ v, live, onOpenSpan }: { v: Verdict; live: Live; onOpenSpan: (id: string) => void }) {
  const target = v.evidence_span_ids[0]
  return (
    <li className={`verdict verdict-${v.result}`}>
      <button
        className="verdict-main"
        disabled={!target}
        title={target ? '根拠の span をツリーで開く' : '根拠になる span はありません（呼ばれていないため）'}
        onClick={() => target && onOpenSpan(target)}
      >
        <span className={`verdict-badge verdict-badge-${v.result}`}>{resultLabel[v.result]}</span>
        <span className="verdict-rule">{v.rule}</span>
        <span className="verdict-msg">{v.message}</span>
      </button>
      {v.evidence_span_ids.length > 0 ? (
        <div className="verdict-evidence">
          <span className="verdict-evidence-label">根拠</span>
          {v.evidence_span_ids.map((id) => (
            <button key={id} className="evidence-link" onClick={() => onOpenSpan(id)}>
              {spanLabel(live.spans.get(id), id, live.session.cwd)}
            </button>
          ))}
        </div>
      ) : null}
    </li>
  )
}

const EXAMPLE = `rules:
  - name: mainに直接pushしない
    expect:
      forbid: { tool: Bash, command_matches: "git push.*main" }`

export default function EvalView({ live, state, onOpenSpan }: {
  live: Live
  state: VerdictState
  onOpenSpan: (spanId: string) => void
}) {
  if (state.kind === 'loading') return <div className="empty">判定中…</div>
  if (state.kind === 'error') return <div className="empty">判定を読み込めませんでした：{state.message}</div>
  const { data } = state
  const turns: Turn[] = [...live.turns.values()].sort((a, b) => a.index - b.index)
  const byTurn = new Map<string, Verdict[]>()
  for (const v of data.verdicts) byTurn.set(v.turn_id, [...(byTurn.get(v.turn_id) ?? []), v])
  const count = (r: Result) => data.verdicts.filter((v) => v.result === r).length
  const judged = turns.filter((t) => byTurn.has(t.id))
  const fileName = data.rules_path.split('/').pop() || 'hv.expect.yaml'

  return (
    <section className="eval-view">
      <div className="eval-summary">
        <span className="eval-path" title={data.rules_path}>
          ルール <code>{data.rules_path || '（cwd が分からないため読めません）'}</code>
          {data.rules_found && data.errors.length === 0 ? `（${data.rule_count} 件）` : null}
        </span>
        {data.verdicts.length > 0 ? (
          <span className="eval-counts">
            <span className="count-fail">違反 {count('fail')}</span>
            <span className="count-unknown">不明 {count('unknown')}</span>
            <span className="count-pass">合格 {count('pass')}</span>
          </span>
        ) : null}
      </div>
      <div className="eval-body">
        {data.errors.length > 0 ? (
          <div className="eval-errors" role="alert">
            <h3>{fileName} に書き間違いがあります。直すまで判定できません。</h3>
            <ul>
              {data.errors.map((e, i) => (
                <li key={i}>
                  <span className="eval-error-line">{e.line > 0 ? `${e.line} 行目` : 'ファイル'}</span>
                  {e.message}
                </li>
              ))}
            </ul>
          </div>
        ) : null}
        {!data.rules_found && data.rules_path ? (
          <div className="eval-missing">
            <p>
              このプロジェクトには <code>.claude/hv.expect.yaml</code> がありません。たとえば次のように書くと、ターンごとに判定します。
            </p>
            <pre>{EXAMPLE}</pre>
          </div>
        ) : null}
        {data.rules_found && data.errors.length === 0 && judged.length === 0 ? (
          <p className="eval-note">どのターンにも当てはまるルールはありません。</p>
        ) : null}
        {judged.map((t) => (
          <div key={t.id} className="eval-turn">
            <h3>
              ターン {t.index + 1}
              <span className="eval-prompt">{t.prompt === null ? '（本文なし）' : truncate(t.prompt, 60)}</span>
              {t.ended_at ? null : <span className="live-dot" title="実行中" />}
            </h3>
            <ul className="verdict-list">
              {byTurn.get(t.id)!.map((v) => (
                <VerdictRow key={v.rule} v={v} live={live} onOpenSpan={onOpenSpan} />
              ))}
            </ul>
          </div>
        ))}
        {judged.length > 0 && judged.length < turns.length ? (
          <p className="eval-note">ルールが当てはまらなかったターン：{turns.length - judged.length}</p>
        ) : null}
      </div>
    </section>
  )
}
