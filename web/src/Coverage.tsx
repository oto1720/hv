import { useEffect, useMemo, useState } from 'react'
import type { Source } from './api'
import { basename, formatTime } from './format'
import { toHash } from './route'
import type { Coverage, CoverageItem, Project, Scope, Unmatched } from './types'

const PERIODS = [
  { key: '7', label: '7日', days: 7 },
  { key: '30', label: '30日', days: 30 },
  { key: 'all', label: 'すべて', days: null },
] as const
type PeriodKey = (typeof PERIODS)[number]['key']

const SCOPES: { key: Scope; label: string }[] = [
  { key: 'project', label: 'プロジェクト' },
  { key: 'user', label: 'ユーザー' },
  { key: 'plugin', label: 'プラグイン' },
]
const scopeLabel = Object.fromEntries(SCOPES.map((s) => [s.key, s.label])) as Record<Scope, string>
const kindLabel: Record<string, string> = { agent: 'エージェント', skill: 'skill', command: 'コマンド' }

function sinceOf(key: PeriodKey): string | null {
  const days = PERIODS.find((p) => p.key === key)!.days
  return days === null ? null : new Date(Date.now() - days * 86_400_000).toISOString()
}

function Kind({ kind }: { kind: string }) {
  return <span className={`badge badge-kind badge-${kind}`}>{kindLabel[kind] ?? kind}</span>
}

// Marks for skills and commands that only one side can invoke.
function Invocability({ item }: { item: CoverageItem }) {
  if (item.kind === 'agent') return null
  if (!item.model_invocable) return <span className="badge badge-slash-only" title="disable-model-invocation: Claude は自分では呼べません">slashのみ</span>
  if (!item.user_invocable) return <span className="badge badge-model-only" title="user-invocable: false: slash では呼べません">自動のみ</span>
  return null
}

function NeverList({ items }: { items: CoverageItem[] }) {
  if (items.length === 0) return <p className="cov-empty">すべて一度以上呼ばれています。</p>
  return (
    <ul className="cov-list">
      {items.map((it) => (
        <li key={`${it.kind}:${it.scope}:${it.name}:${it.path}`} title={it.path}>
          <Kind kind={it.kind} />
          <span className="cov-name">{it.name}</span>
          <span className="badge badge-scope">{scopeLabel[it.scope]}</span>
          <Invocability item={it} />
          {it.description ? <span className="cov-desc">{it.description}</span> : null}
        </li>
      ))}
    </ul>
  )
}

function UnmatchedList({ items, empty }: { items: Unmatched[]; empty: string }) {
  if (items.length === 0) return <p className="cov-empty">{empty}</p>
  return (
    <ul className="cov-list">
      {items.map((u) => (
        <li key={`${u.kind}:${u.name}`}>
          <Kind kind={u.kind} />
          <span className="cov-name">{u.name}</span>
          <span className="cov-desc">
            {u.count} 回 · {u.sessions} セッション · 最後 {formatTime(u.last_invoked_at)}
          </span>
        </li>
      ))}
    </ul>
  )
}

function CountsTable({ items }: { items: CoverageItem[] }) {
  const rows = [...items].sort((a, b) => b.counts.total - a.counts.total || a.name.localeCompare(b.name))
  const n = (v: number, agent: boolean) => (agent ? '—' : v)
  return (
    <table className="cov-table">
      <thead>
        <tr>
          <th>種類</th>
          <th>名前</th>
          <th>スコープ</th>
          <th className="num">slash</th>
          <th className="num">自動</th>
          <th className="num">合計</th>
          <th>最後に呼ばれた</th>
        </tr>
      </thead>
      <tbody>
        {rows.map((it) => {
          const agent = it.kind === 'agent'
          return (
            <tr key={`${it.kind}:${it.scope}:${it.name}:${it.path}`} className={it.counts.total === 0 ? 'cov-zero' : ''} title={it.description ?? ''}>
              <td>
                <Kind kind={it.kind} />
              </td>
              <td>
                <span className="cov-name">{it.name}</span> <Invocability item={it} />
              </td>
              <td>{scopeLabel[it.scope]}</td>
              <td className="num">{n(it.counts.slash, agent)}</td>
              <td className="num">{n(it.counts.model, agent)}</td>
              <td className="num total">{it.counts.total}</td>
              <td>{it.last_invoked_at ? formatTime(it.last_invoked_at) : ''}</td>
            </tr>
          )
        })}
      </tbody>
    </table>
  )
}

export default function CoverageView({ source, cwd, onSelectProject }: {
  source: Source
  cwd: string | null
  onSelectProject: (cwd: string, replace: boolean) => void
}) {
  const [projects, setProjects] = useState<Project[] | null>(null)
  const [period, setPeriod] = useState<PeriodKey>('30')
  const [scopes, setScopes] = useState<Set<Scope>>(() => new Set<Scope>(['project', 'user']))
  const [report, setReport] = useState<Coverage | null>(null)
  const [error, setError] = useState<string | null>(null)

  useEffect(() => {
    source.listProjects().then(setProjects, (e) => setError(String(e)))
  }, [source])

  // Open the most recently used project when none is in the URL.
  useEffect(() => {
    if (!cwd && projects?.length) onSelectProject(projects[0].cwd, true)
  }, [cwd, projects])

  useEffect(() => {
    if (!cwd) return
    let disposed = false
    setError(null)
    source.getCoverage(cwd, sinceOf(period)).then(
      (r) => !disposed && setReport(r),
      (e) => !disposed && setError(String(e)),
    )
    return () => {
      disposed = true
    }
  }, [source, cwd, period])

  const shown = report?.cwd === cwd ? report : null
  const visible = useMemo(() => shown?.items.filter((it) => scopes.has(it.scope)) ?? [], [shown, scopes])
  const never = useMemo(() => shown?.never_invoked.filter((it) => scopes.has(it.scope)) ?? [], [shown, scopes])
  const perScope = (s: Scope) => shown?.items.filter((it) => it.scope === s).length ?? 0
  const toggle = (s: Scope) =>
    setScopes((prev) => {
      const next = new Set(prev)
      if (next.has(s)) next.delete(s)
      else next.add(s)
      return next
    })

  const options = projects ?? []
  const listed = cwd && !options.some((p) => p.cwd === cwd) ? [{ cwd, sessions: 0, last_session_at: null, version: null }, ...options] : options

  return (
    <section className="coverage">
      <div className="cov-controls">
        <label>
          プロジェクト{' '}
          <select value={cwd ?? ''} onChange={(e) => onSelectProject(e.target.value, false)}>
            {listed.length === 0 ? <option value="">（なし）</option> : null}
            {listed.map((p) => (
              <option key={p.cwd} value={p.cwd} title={p.cwd}>
                {basename(p.cwd)} — {p.cwd}（{p.sessions} セッション）
              </option>
            ))}
          </select>
        </label>
        <div className="cov-periods">
          {PERIODS.map((p) => (
            <button key={p.key} className={period === p.key ? 'selected' : ''} onClick={() => setPeriod(p.key)}>
              {p.label}
            </button>
          ))}
        </div>
        <div className="cov-scopes">
          {SCOPES.map((s) => (
            <label key={s.key}>
              <input type="checkbox" checked={scopes.has(s.key)} onChange={() => toggle(s.key)} /> {s.label}（{perScope(s.key)}）
            </label>
          ))}
        </div>
      </div>

      {error ? <p className="notice error">読み込みに失敗しました：{error}</p> : null}
      {projects?.length === 0 && !cwd ? (
        <div className="empty">
          <h2>まだプロジェクトがありません</h2>
          <p>
            <code>hv import</code> で過去のセッションを取り込むか、<code>hv index &lt;dir&gt;</code> でプロジェクトのハーネスを記録してください。
          </p>
        </div>
      ) : null}

      {shown ? (
        <div className="cov-body">
          <p className="cov-summary">
            {shown.sessions} セッション ·{' '}
            {shown.version
              ? `ハーネス ${shown.version.hash.slice(0, 8)}（${formatTime(shown.version.last_seen_at)} に記録）`
              : shown.inventory_error
                ? `ハーネスを読めませんでした：${shown.inventory_error}`
                : `ハーネス ${shown.hash.slice(0, 8)}（未記録・いまの定義を読みました）`}
            {shown.git_commit ? ` · commit ${shown.git_commit.slice(0, 7)}` : ''}
            {' · '}
            <a href={toHash({ view: 'versions', cwd: shown.cwd, a: null, b: null })}>バージョンを比べる</a>
          </p>

          <section className="cov-card cov-never">
            <h2>
              一度も呼ばれていない <span className="cov-count">{never.length}</span>
              <span className="cov-of"> / {visible.length} 件</span>
            </h2>
            <NeverList items={never} />
          </section>

          <section className="cov-card">
            <h2>呼び出し回数</h2>
            {visible.length === 0 ? <p className="cov-empty">選んだスコープに定義がありません。</p> : <CountsTable items={visible} />}
          </section>

          <div className="cov-pair">
            <section className="cov-card">
              <h2>
                定義にないのに呼ばれた <span className="cov-count">{shown.undefined_invoked.length}</span>
              </h2>
              <UnmatchedList items={shown.undefined_invoked} empty="ありません。" />
            </section>
            <section className="cov-card">
              <h2>
                組み込み <span className="cov-count">{shown.builtin_invoked.length}</span>
              </h2>
              <p className="cov-note">Claude Code に最初からあるもの（定義ファイルなしで一覧に出ていたもの）</p>
              <UnmatchedList items={shown.builtin_invoked} empty="ありません。" />
            </section>
          </div>
        </div>
      ) : cwd && !error ? (
        <div className="empty">読み込み中…</div>
      ) : null}
    </section>
  )
}
