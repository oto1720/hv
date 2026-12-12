import { ReactFlowProvider } from '@xyflow/react'
import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import type { Source } from './api'
import CoverageView from './Coverage'
import EvalView, { failCount, useVerdicts } from './Eval'
import { buildGraph } from './layout'
import type { Live } from './live'
import { type Route, useRoute } from './route'
import SessionList from './SessionList'
import SpanPanel from './SpanPanel'
import Tree from './Tree'
import type { SessionSummary, Turn } from './types'
import { useLiveSession } from './useLiveSession'
import VersionsView from './Versions'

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

// More turns than this and the turn tabs become a dropdown.
const TAB_LIMIT = 8
// A session with more spans than this opens on its latest turn: "すべて"
// would lay out every call of a long session (thousands of rows) at once.
const LARGE_SESSION = 300

function initialTurn(live: Live): string | null {
  if (live.spans.size <= LARGE_SESSION) return null
  let last: Turn | null = null
  for (const t of live.turns.values()) if (!last || t.index > last.index) last = t
  return last?.id ?? null
}

function SessionView({ live, fresh, spanId, onSelectSpan, centerOn, onCentered }: {
  live: Live
  fresh: ReadonlySet<string>
  spanId: string | null
  onSelectSpan: (id: string | null) => void
  centerOn: string | null
  onCentered: () => void
}) {
  const [turnId, setTurnId] = useState<string | null>(() => initialTurn(live))
  const turns = useMemo(() => [...live.turns.values()].sort((a, b) => a.index - b.index), [live.turns])
  const turnLabel = (t: Turn, i: number) => `ターン ${i + 1}: ${t.prompt === null ? '（本文なし）' : truncate(t.prompt, 24)}`

  // A reset delta can re-split turns: a selected turn that no longer exists falls back to all.
  useEffect(() => {
    if (turnId !== null && !live.turns.has(turnId)) setTurnId(null)
  }, [turnId, live.turns])
  const graph = useMemo(() => buildGraph(live, turnId), [live, turnId])
  const span = spanId ? live.spans.get(spanId) : undefined
  const onSelect = useCallback((id: string) => onSelectSpan(id), [onSelectSpan])

  // A linked span hidden by the turn filter: show its turn (or every turn,
  // if it is not in its own) so it can be centered.
  useEffect(() => {
    const span = centerOn ? live.spans.get(centerOn) : undefined
    if (!span || turnId === null || graph.locate(span.id)) return
    const own = span.turn_id ?? null
    setTurnId(own !== turnId ? own : null)
  }, [centerOn, live.spans, graph, turnId])

  return (
    <section className="session-view">
      <div className="turn-tabs">
        {turns.length > TAB_LIMIT ? (
          <select value={turnId ?? ''} onChange={(e) => setTurnId(e.target.value || null)}>
            <option value="">すべて（{turns.length} ターン · span {live.spans.size}）</option>
            {turns.map((t, i) => (
              <option key={t.id} value={t.id}>
                {turnLabel(t, i)}
              </option>
            ))}
          </select>
        ) : (
          <>
            <button className={turnId === null ? 'selected' : ''} onClick={() => setTurnId(null)}>
              すべて
            </button>
            {turns.map((t, i) => (
              <button key={t.id} className={turnId === t.id ? 'selected' : ''} onClick={() => setTurnId(t.id)} title={t.prompt ?? ''}>
                {turnLabel(t, i)}
              </button>
            ))}
          </>
        )}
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

type SessionsRoute = Extract<Route, { view: 'sessions' }>

function Sessions({ source, route, navigate, external }: {
  source: Source
  route: SessionsRoute
  navigate: (r: Route, replace?: boolean) => void
  external: number
}) {
  const { sessions, error } = useSessions(source)
  const { state, fresh } = useLiveSession(source, route.sessionId)
  const verdicts = useVerdicts(source, route.sessionId, state.kind === 'ready' ? state.live : null, route.tab)
  const [centerOn, setCenterOn] = useState(route.spanId)
  const onCentered = useCallback(() => setCenterOn(null), [])

  useEffect(() => {
    if (external > 0) setCenterOn(route.spanId)
  }, [external])

  // Open the newest session when nothing is selected.
  useEffect(() => {
    if (!route.sessionId && sessions?.length) navigate({ view: 'sessions', sessionId: sessions[0].id, spanId: null, tab: route.tab }, true)
  }, [route.sessionId, sessions])

  const onSelectSpan = useCallback(
    (spanId: string | null) => navigate({ view: 'sessions', sessionId: route.sessionId, spanId, tab: 'tree' }),
    [route.sessionId],
  )
  // From the judging view: open the tree on a verdict's evidence span.
  const openSpan = useCallback(
    (spanId: string) => {
      navigate({ view: 'sessions', sessionId: route.sessionId, spanId, tab: 'tree' })
      setCenterOn(spanId)
    },
    [route.sessionId],
  )
  const fails = failCount(verdicts)
  const sessionTabs = (
    <div className="session-tabs">
      <button
        className={route.tab === 'tree' ? 'selected' : ''}
        onClick={() => route.tab !== 'tree' && navigate({ view: 'sessions', sessionId: route.sessionId, spanId: null, tab: 'tree' })}
      >
        ツリー
      </button>
      <button
        className={route.tab === 'eval' ? 'selected' : ''}
        onClick={() => route.tab !== 'eval' && navigate({ view: 'sessions', sessionId: route.sessionId, spanId: null, tab: 'eval' })}
      >
        判定{fails > 0 ? <span className="tab-fails">違反 {fails}</span> : null}
      </button>
    </div>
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
  } else if (route.tab === 'eval') {
    main = (
      <>
        {sessionTabs}
        <EvalView live={state.live} state={verdicts} onOpenSpan={openSpan} />
      </>
    )
  } else {
    main = (
      <>
        {sessionTabs}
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
      </>
    )
  }

  return (
    <div className="app">
      <SessionList
        sessions={sessions}
        error={error}
        selectedId={route.sessionId}
        onSelect={(id) => navigate({ view: 'sessions', sessionId: id, spanId: null, tab: route.tab })}
      />
      <main>{main}</main>
    </div>
  )
}

export default function App({ source }: { source: Source }) {
  const { route, navigate, external } = useRoute()
  // Each view reopens where it was left.
  const last = useRef<Record<Route['view'], Route>>({
    sessions: { view: 'sessions', sessionId: null, spanId: null, tab: 'tree' },
    coverage: { view: 'coverage', cwd: null },
    versions: { view: 'versions', cwd: null, a: null, b: null },
  })
  last.current[route.view] = route
  const tab = (view: Route['view'], label: string) => (
    <button className={route.view === view ? 'selected' : ''} onClick={() => route.view !== view && navigate(last.current[view])}>
      {label}
    </button>
  )
  return (
    <div className="shell">
      <header className="topbar">
        <span className="brand">hv</span>
        <nav className="view-tabs">
          {tab('sessions', 'セッション')}
          {tab('coverage', 'カバレッジ')}
          {tab('versions', 'バージョン比較')}
        </nav>
      </header>
      {route.view === 'coverage' ? (
        <CoverageView source={source} cwd={route.cwd} onSelectProject={(cwd, replace) => navigate({ view: 'coverage', cwd }, replace)} />
      ) : route.view === 'versions' ? (
        <VersionsView
          source={source}
          cwd={route.cwd}
          a={route.a}
          b={route.b}
          onChange={(cwd, a, b, replace) => navigate({ view: 'versions', cwd, a, b }, replace)}
        />
      ) : (
        <Sessions source={source} route={route} navigate={navigate} external={external} />
      )}
    </div>
  )
}
