import { ReactFlowProvider } from '@xyflow/react'
import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import type { Source } from './api'
import { buildGraph } from './layout'
import type { Live } from './live'
import { useRoute } from './route'
import SessionList from './SessionList'
import SpanPanel from './SpanPanel'
import Tree from './Tree'
import type { SessionSummary } from './types'
import { useLiveSession } from './useLiveSession'

const POLL_MS = 5000

function useSessions(source: Source) {
  const [sessions, setSessions] = useState<SessionSummary[] | null>(null)
  const [error, setError] = useState<string | null>(null)
  const known = useRef(new Set<string>())
  useEffect(() => {
    let disposed = false
    const refresh = () =>
      source.listSessions().then(
        (list) => {
          if (disposed) return
          known.current = new Set(list.map((s) => s.id))
          setSessions(list)
          setError(null)
        },
        (e) => !disposed && setError(String(e)),
      )
    void refresh()
    const timer = setInterval(refresh, POLL_MS)
    const unsubscribe = source.subscribe(null, {
      onOpen: () => {},
      // A new session, or a changed session row (e.g. ended), changes the list.
      onDelta: (d) => (d.session !== null || !known.current.has(d.session_id)) && void refresh(),
    })
    return () => {
      disposed = true
      clearInterval(timer)
      unsubscribe()
    }
  }, [source])
  return { sessions, error }
}

function truncate(s: string, n: number) {
  const line = s.split('\n')[0]
  return line.length > n ? `${line.slice(0, n)}…` : line
}

function SessionView({ live, fresh, spanId, onSelectSpan, centerOn, onCentered }: {
  live: Live
  fresh: ReadonlySet<string>
  spanId: string | null
  onSelectSpan: (id: string | null) => void
  centerOn: string | null
  onCentered: () => void
}) {
  const [turnId, setTurnId] = useState<string | null>(null)
  const turns = useMemo(() => [...live.turns.values()].sort((a, b) => a.index - b.index), [live.turns])
  const graph = useMemo(() => buildGraph(live, turnId), [live, turnId])
  const span = spanId ? live.spans.get(spanId) : undefined
  const onSelect = useCallback((id: string) => onSelectSpan(id), [onSelectSpan])

  // A linked span hidden by the turn filter: show every turn so it can be centered.
  useEffect(() => {
    if (centerOn && live.spans.has(centerOn) && !graph.locate(centerOn)) setTurnId(null)
  }, [centerOn, live.spans, graph])

  return (
    <section className="session-view">
      <div className="turn-tabs">
        <button className={turnId === null ? 'selected' : ''} onClick={() => setTurnId(null)}>
          すべて
        </button>
        {turns.map((t, i) => (
          <button key={t.id} className={turnId === t.id ? 'selected' : ''} onClick={() => setTurnId(t.id)} title={t.prompt ?? ''}>
            ターン {i + 1}: {t.prompt === null ? '（本文なし）' : truncate(t.prompt, 24)}
          </button>
        ))}
      </div>
      {live.spans.size === 0 ? (
        <p className="notice">まだ記録がありません。Claude Code でプロンプトを送ると、ここにエージェントと skill が現れます。</p>
      ) : null}
      <div className="canvas">
        <Tree
          graph={graph}
          cwd={live.session.cwd}
          selectedSpanId={spanId}
          fresh={fresh}
          onSelect={onSelect}
          centerOn={centerOn}
          onCentered={onCentered}
        />
        {span ? <SpanPanel span={span} onClose={() => onSelectSpan(null)} /> : null}
      </div>
    </section>
  )
}

export default function App({ source }: { source: Source }) {
  const { route, navigate, external } = useRoute()
  const { sessions, error } = useSessions(source)
  const { state, fresh } = useLiveSession(source, route.sessionId)
  const [centerOn, setCenterOn] = useState(route.spanId)
  const onCentered = useCallback(() => setCenterOn(null), [])

  useEffect(() => {
    if (external > 0) setCenterOn(route.spanId)
  }, [external])

  // Open the newest session when nothing is selected.
  useEffect(() => {
    if (!route.sessionId && sessions?.length) navigate({ sessionId: sessions[0].id, spanId: null }, true)
  }, [route.sessionId, sessions])

  const onSelectSpan = useCallback(
    (spanId: string | null) => navigate({ sessionId: route.sessionId, spanId }),
    [route.sessionId],
  )

  let main
  if (!route.sessionId) {
    main = sessions?.length === 0 ? (
      <div className="empty">
        <h2>まだセッションがありません</h2>
        <ol>
          <li>
            ターミナルで <code>hv serve</code> を起動します。
          </li>
          <li>
            Claude Code の hooks に <code>hv hook</code> を登録します。
          </li>
          <li>Claude Code でいつもどおり作業すると、ここにセッションが現れます。</li>
        </ol>
      </div>
    ) : (
      <div className="empty">左の一覧からセッションを選んでください。</div>
    )
  } else if (state.kind === 'loading' || (state.kind === 'ready' && state.live.session.id !== route.sessionId)) {
    main = <div className="empty">読み込み中…</div>
  } else if (state.kind === 'notFound') {
    main = <div className="empty">セッションが見つかりません。</div>
  } else if (state.kind === 'error') {
    main = <div className="empty">読み込みに失敗しました：{state.message}</div>
  } else {
    main = (
      <ReactFlowProvider key={route.sessionId}>
        <SessionView
          live={state.live}
          fresh={fresh}
          spanId={route.spanId}
          onSelectSpan={onSelectSpan}
          centerOn={centerOn}
          onCentered={onCentered}
        />
      </ReactFlowProvider>
    )
  }

  return (
    <div className="app">
      <SessionList
        sessions={sessions}
        error={error}
        selectedId={route.sessionId}
        onSelect={(id) => navigate({ sessionId: id, spanId: null })}
      />
      <main>{main}</main>
    </div>
  )
}
