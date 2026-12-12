import { useEffect, useState } from 'react'
import type { Source } from './api'
import { basename, formatTime } from './format'
import type { Comparison, FileChange, InvocationRow, Invocations, Presence, Project, RuleRow, Tally, VersionStats } from './types'

// A difference at least this large is emphasized: 20 points for rates, a
// quarter of A's value for tool calls per turn.
const LARGE_RATE = 0.2
const LARGE_RATIO = 0.25
// Fewer turns than this on either side and the numbers are flagged as thin.
const FEW_TURNS = 10

const kindLabel: Record<string, string> = {
  agent: 'エージェント', skill: 'skill', command: 'コマンド', claude_md: 'CLAUDE.md', rule: 'ルール', hooks: 'hooks', plugin: 'プラグイン',
}
const changeLabel: Record<FileChange['change'], string> = { added: '追加', removed: '削除', changed: '変更' }
const scopeLabel: Record<string, string> = { project: 'プロジェクト', user: 'ユーザー', plugin: 'プラグイン' }
const presenceNote: Record<Presence, string> = {
  defined: '',
  builtin: '組み込み',
  undefined: '定義なし',
  absent: 'このバージョンにはない',
}

const pct = (r: number | null) => (r === null ? '—' : `${Math.round(r * 100)}%`)
const num = (x: number | null) => (x === null ? '—' : x.toFixed(x % 1 === 0 ? 0 : 2))
const short = (v: { id: number; hash: string }) => `#${v.id} ${v.hash.slice(0, 8)}`

function versionLabel(v: VersionStats) {
  const commit = v.git_commit ? ` · commit ${v.git_commit.slice(0, 7)}` : ''
  return `${short(v)} · ${formatTime(v.captured_at)}〜${formatTime(v.last_seen_at)} · ${v.sessions} セッション / ${v.turns} ターン${commit}`
}

// The two most recently seen versions that have sessions, older one as A.
function defaults(versions: VersionStats[]): [number, number] | null {
  const used = versions.filter((v) => v.sessions > 0)
  const [b, a] = [...used, ...versions.filter((v) => v.sessions === 0)]
  return a && b ? [a.id, b.id] : null
}

function Delta({ a, b, unit, large }: { a: number | null; b: number | null; unit: 'pt' | ''; large: boolean }) {
  if (a === null || b === null) return <span className="vd-delta">—</span>
  const d = unit === 'pt' ? Math.round((b - a) * 100) : b - a
  if (d === 0) return <span className="vd-delta vd-same">±0{unit}</span>
  const text = unit === 'pt' ? `${d > 0 ? '+' : ''}${d}pt` : `${d > 0 ? '+' : ''}${d.toFixed(2)}`
  return <span className={`vd-delta ${d > 0 ? 'vd-up' : 'vd-down'}${large ? ' vd-large' : ''}`}>{d > 0 ? '▲' : '▼'} {text}</span>
}

function rateDelta(a: number | null, b: number | null) {
  return a !== null && b !== null ? Math.abs(b - a) : 0
}

function Files({ files }: { files: FileChange[] }) {
  if (files.length === 0) return <p className="cov-empty">.claude/ の定義に違いはありません。</p>
  return (
    <ul className="vd-files">
      {files.map((f) => (
        <li key={`${f.scope}:${f.plugin ?? ''}:${f.path}:${f.kind}`}>
          <div className="vd-file-head">
            <span className={`badge vd-change vd-${f.change}`}>{changeLabel[f.change]}</span>
            <span className="badge badge-scope">{scopeLabel[f.scope] ?? f.scope}</span>
            <span className="badge badge-kind">{kindLabel[f.kind] ?? f.kind}</span>
            <span className="cov-name">{f.name}</span>
            <code className="vd-path">{f.plugin ? `${f.plugin}: ` : ''}{f.path || '（プラグイン）'}</code>
            {f.version_a !== f.version_b ? (
              <span className="cov-desc">
                {f.version_a ?? '—'} → {f.version_b ?? '—'}
              </span>
            ) : null}
          </div>
          {f.description_a !== f.description_b ? (
            <div className="vd-desc">
              {f.change !== 'added' ? (
                <div className="vd-before">
                  <span className="vd-desc-label">A</span>
                  {f.description_a ?? '（description なし）'}
                </div>
              ) : null}
              {f.change !== 'removed' ? (
                <div className="vd-after">
                  <span className="vd-desc-label">B</span>
                  {f.description_b ?? '（description なし）'}
                </div>
              ) : null}
            </div>
          ) : f.change === 'changed' && f.description_a ? (
            <p className="vd-desc-same">description は同じ（本文が変わりました）</p>
          ) : null}
        </li>
      ))}
    </ul>
  )
}

function RateCell({ inv, total, skill }: { inv: Invocations; total: number; skill: boolean }) {
  const note = presenceNote[inv.presence]
  return (
    <td className="num vd-rate">
      <div>
        <strong>{pct(inv.rate)}</strong> <span className="vd-frac">{inv.turns}/{total}</span>
      </div>
      {skill && inv.turns > 0 ? (
        <div className="vd-split">
          <span className="vd-slash">slash {pct(inv.slash_rate)}</span> · <span className="vd-model">自動 {pct(inv.model_rate)}</span>
        </div>
      ) : null}
      {note ? <div className="vd-presence">{note}</div> : null}
    </td>
  )
}

function InvocationTable({ rows, cmp }: { rows: InvocationRow[]; cmp: Comparison }) {
  const [showIdle, setShowIdle] = useState(false)
  const idle = rows.filter((r) => r.a.turns === 0 && r.b.turns === 0)
  const shown = rows.filter((r) => showIdle || r.a.turns > 0 || r.b.turns > 0).sort(
    (x, y) => rateDelta(y.a.rate, y.b.rate) - rateDelta(x.a.rate, x.b.rate) || x.name.localeCompare(y.name),
  )
  return (
    <>
      <label className="vd-toggle">
        <input type="checkbox" checked={showIdle} onChange={(e) => setShowIdle(e.target.checked)} /> どちらでも呼ばれていないものも表示（{idle.length}）
      </label>
      {shown.length === 0 ? (
        <p className="cov-empty">どちらのバージョンでも、agent / skill は呼ばれていません。</p>
      ) : (
        <table className="cov-table vd-table">
          <thead>
            <tr>
              <th>種類</th>
              <th>名前</th>
              <th className="num">A</th>
              <th className="num">B</th>
              <th className="num">差</th>
            </tr>
          </thead>
          <tbody>
            {shown.map((r) => {
              const large = rateDelta(r.a.rate, r.b.rate) >= LARGE_RATE
              const skill = r.kind !== 'agent'
              return (
                <tr key={`${r.kind}:${r.name}`} className={large ? 'vd-row-large' : ''} title={r.description ?? ''}>
                  <td>
                    <span className={`badge badge-kind badge-${r.kind}`}>{kindLabel[r.kind] ?? r.kind}</span>
                  </td>
                  <td>
                    <span className="cov-name">{r.name}</span>
                    {r.scope ? <span className="badge badge-scope">{scopeLabel[r.scope]}</span> : null}
                  </td>
                  <RateCell inv={r.a} total={cmp.a.turns} skill={skill} />
                  <RateCell inv={r.b} total={cmp.b.turns} skill={skill} />
                  <td className="num">
                    <Delta a={r.a.rate} b={r.b.rate} unit="pt" large={large} />
                  </td>
                </tr>
              )
            })}
          </tbody>
        </table>
      )}
    </>
  )
}

function TallyCell({ t }: { t: Tally }) {
  return (
    <td className="num vd-rate">
      <div>
        <strong>{pct(t.pass_rate)}</strong>
      </div>
      <div className="vd-split">
        合格 {t.pass} · 違反 {t.fail}
        {t.unknown > 0 ? ` · 不明 ${t.unknown}` : ''}
      </div>
    </td>
  )
}

function Rules({ cmp }: { cmp: Comparison }) {
  if (!cmp.rules_found) return <p className="cov-empty"><code>{cmp.rules_path}</code> がありません。</p>
  if (cmp.rule_errors.length > 0)
    return (
      <div className="notice error">
        <code>{cmp.rules_path}</code> を読めませんでした：
        <ul>
          {cmp.rule_errors.map((e, i) => (
            <li key={i}>{e.line > 0 ? `${e.line} 行目：` : ''}{e.message}</li>
          ))}
        </ul>
      </div>
    )
  if (cmp.rules.length === 0) return <p className="cov-empty">ルールがありません。</p>
  return (
    <table className="cov-table vd-table">
      <thead>
        <tr>
          <th>ルール</th>
          <th className="num">A</th>
          <th className="num">B</th>
          <th className="num">差</th>
        </tr>
      </thead>
      <tbody>
        {cmp.rules.map((r: RuleRow) => {
          const large = rateDelta(r.a.pass_rate, r.b.pass_rate) >= LARGE_RATE
          return (
            <tr key={r.rule} className={large ? 'vd-row-large' : ''}>
              <td className="cov-name">{r.rule}</td>
              <TallyCell t={r.a} />
              <TallyCell t={r.b} />
              <td className="num">
                <Delta a={r.a.pass_rate} b={r.b.pass_rate} unit="pt" large={large} />
              </td>
            </tr>
          )
        })}
      </tbody>
    </table>
  )
}

function largeRatio(a: number | null, b: number | null) {
  if (a === null || b === null) return false
  return a === 0 ? b > 0 : Math.abs(b - a) / a >= LARGE_RATIO
}

function Tools({ cmp }: { cmp: Comparison }) {
  const rows = [
    { label: '平均', a: cmp.a.tools_per_turn_mean, b: cmp.b.tools_per_turn_mean },
    { label: '中央値', a: cmp.a.tools_per_turn_median, b: cmp.b.tools_per_turn_median },
  ]
  return (
    <table className="cov-table vd-table">
      <thead>
        <tr>
          <th></th>
          <th className="num">A</th>
          <th className="num">B</th>
          <th className="num">差</th>
        </tr>
      </thead>
      <tbody>
        {rows.map((r) => {
          const large = largeRatio(r.a, r.b)
          return (
            <tr key={r.label} className={large ? 'vd-row-large' : ''}>
              <td>{r.label}</td>
              <td className="num">{num(r.a)}</td>
              <td className="num">{num(r.b)}</td>
              <td className="num">
                <Delta a={r.a} b={r.b} unit="" large={large} />
              </td>
            </tr>
          )
        })}
        <tr className="vd-total">
          <td>合計</td>
          <td className="num">{cmp.a.tool_calls} 回</td>
          <td className="num">{cmp.b.tool_calls} 回</td>
          <td></td>
        </tr>
      </tbody>
    </table>
  )
}

function Sample({ label, side }: { label: string; side: Comparison['a'] }) {
  return (
    <div className={`vd-sample${side.turns < FEW_TURNS ? ' vd-thin' : ''}`}>
      <span className="vd-side">{label}</span> {short(side)} <span className="cov-desc">{formatTime(side.captured_at)} に記録</span>
      <div>
        <strong>{side.sessions}</strong> セッション · <strong>{side.turns}</strong> ターン
      </div>
    </div>
  )
}

export default function VersionsView({ source, cwd, a, b, onChange }: {
  source: Source
  cwd: string | null
  a: number | null
  b: number | null
  onChange: (cwd: string | null, a: number | null, b: number | null, replace: boolean) => void
}) {
  const [projects, setProjects] = useState<Project[] | null>(null)
  const [versions, setVersions] = useState<{ cwd: string; list: VersionStats[] } | null>(null)
  const [cmp, setCmp] = useState<Comparison | null>(null)
  const [error, setError] = useState<string | null>(null)

  useEffect(() => {
    source.listProjects().then(setProjects, (e) => setError(String(e)))
  }, [source])

  useEffect(() => {
    if (!cwd && projects?.length) onChange(projects[0].cwd, null, null, true)
  }, [cwd, projects])

  useEffect(() => {
    if (!cwd) return
    let disposed = false
    source.listVersions(cwd).then(
      (list) => !disposed && setVersions({ cwd, list }),
      (e) => !disposed && setError(String(e)),
    )
    return () => {
      disposed = true
    }
  }, [source, cwd])

  const list = versions?.cwd === cwd ? versions.list : null
  useEffect(() => {
    if (!cwd || !list || (a !== null && b !== null)) return
    const d = defaults(list)
    if (d) onChange(cwd, d[0], d[1], true)
  }, [cwd, list, a, b])

  useEffect(() => {
    if (!cwd || a === null || b === null) return
    let disposed = false
    setError(null)
    source.compare(cwd, a, b).then(
      (r) => !disposed && setCmp(r),
      (e) => !disposed && setError(String(e)),
    )
    return () => {
      disposed = true
    }
  }, [source, cwd, a, b])

  // The previous comparison stays up, dimmed, while the next one loads, so
  // picking another version does not collapse the page and lose the scroll.
  const shown = cmp?.cwd === cwd ? cmp : null
  const stale = shown !== null && (shown.a.id !== a || shown.b.id !== b)
  const options = projects ?? []
  const listed = cwd && !options.some((p) => p.cwd === cwd) ? [{ cwd, sessions: 0, last_session_at: null, version: null }, ...options] : options

  const versionSelect = (value: number | null, set: (id: number) => void) => (
    <select value={value ?? ''} onChange={(e) => set(Number(e.target.value))}>
      {value === null ? <option value="">（選んでください）</option> : null}
      {(list ?? []).map((v) => (
        <option key={v.id} value={v.id}>
          {versionLabel(v)}
        </option>
      ))}
    </select>
  )

  return (
    <section className="coverage versions">
      <div className="cov-controls">
        <label>
          プロジェクト{' '}
          <select value={cwd ?? ''} onChange={(e) => onChange(e.target.value, null, null, false)}>
            {listed.length === 0 ? <option value="">（なし）</option> : null}
            {listed.map((p) => (
              <option key={p.cwd} value={p.cwd} title={p.cwd}>
                {basename(p.cwd)} — {p.cwd}（{p.sessions} セッション）
              </option>
            ))}
          </select>
        </label>
        {list && list.length >= 2 ? (
          <div className="vd-pick">
            <label>
              <span className="vd-side">A</span> {versionSelect(a, (id) => onChange(cwd, id, b, false))}
            </label>
            <button title="A と B を入れ替える" onClick={() => onChange(cwd, b, a, false)}>
              ⇄
            </button>
            <label>
              <span className="vd-side">B</span> {versionSelect(b, (id) => onChange(cwd, a, id, false))}
            </label>
          </div>
        ) : null}
      </div>

      {error ? <p className="notice error">読み込みに失敗しました：{error}</p> : null}
      {list && list.length < 2 ? (
        <div className="empty">
          <h2>比べるには、記録されたバージョンが2つ以上必要です</h2>
          <p>
            このプロジェクトのバージョンは {list.length} つです。<code>.claude/</code> を変えてから Claude Code のセッションを始めると、新しいバージョンとして記録されます。
          </p>
        </div>
      ) : null}

      {shown ? (
        <div className={`cov-body${stale ? ' vd-stale' : ''}`}>
          <div className="vd-samples">
            <Sample label="A" side={shown.a} />
            <Sample label="B" side={shown.b} />
          </div>
          {shown.a.turns < FEW_TURNS || shown.b.turns < FEW_TURNS ? (
            <p className="cov-note vd-thin-note">ターン数が {FEW_TURNS} 未満のバージョンがあります。差は偶然の範囲かもしれません（検定はしていません）。</p>
          ) : null}

          <section className="cov-card">
            <h2>
              変わったファイル <span className="cov-count">{shown.files.length}</span>
            </h2>
            <Files files={shown.files} />
          </section>

          <section className="cov-card">
            <h2>呼び出し率</h2>
            <p className="cov-note">そのバージョンのターンのうち、1回以上呼ばれたターンの割合。</p>
            <InvocationTable rows={shown.invocations} cmp={shown} />
          </section>

          <section className="cov-card">
            <h2>ルールごとの pass 率</h2>
            <p className="cov-note">いまの hv.expect.yaml で両方を判定。pass 率は 合格 /（合格 + 違反）で、不明は含めません。</p>
            <Rules cmp={shown} />
          </section>

          <section className="cov-card">
            <h2>1ターンあたりのツール呼び出し</h2>
            <p className="cov-note">サブエージェントの中の呼び出しも含みます。</p>
            <Tools cmp={shown} />
          </section>
        </div>
      ) : cwd && !error && !(list && list.length < 2) ? (
        <div className="empty">読み込み中…</div>
      ) : null}
    </section>
  )
}
