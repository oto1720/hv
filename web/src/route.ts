import { useEffect, useState } from 'react'

// #/s/<session>[/span/<spanId>] — the session tree, optionally on one span.
// #/s/<session>/eval — the session judged against .claude/hv.expect.yaml.
// #/coverage[/<cwd>] — the coverage view of one project.
// #/versions[/<cwd>][?a=<id>&b=<id>] — two harness versions of one project side by side.
export type SessionTab = 'tree' | 'eval'
export type Route =
  | { view: 'sessions'; sessionId: string | null; spanId: string | null; tab: SessionTab }
  | { view: 'coverage'; cwd: string | null }
  | { view: 'versions'; cwd: string | null; a: number | null; b: number | null }

const versionId = (q: URLSearchParams, k: string) => {
  const n = Number(q.get(k))
  return q.has(k) && Number.isInteger(n) && n > 0 ? n : null
}

export function parseHash(hash: string): Route {
  const c = /^#\/coverage(?:\/(.+))?$/.exec(hash)
  if (c) return { view: 'coverage', cwd: c[1] ? decodeURIComponent(c[1]) : null }
  const v = /^#\/versions(?:\/([^?]+))?(?:\?(.*))?$/.exec(hash)
  if (v) {
    const q = new URLSearchParams(v[2] ?? '')
    return { view: 'versions', cwd: v[1] ? decodeURIComponent(v[1]) : null, a: versionId(q, 'a'), b: versionId(q, 'b') }
  }
  const m = /^#\/s\/([^/]+)(?:\/span\/([^/]+)|\/(eval))?/.exec(hash)
  return {
    view: 'sessions',
    sessionId: m ? decodeURIComponent(m[1]) : null,
    spanId: m?.[2] ? decodeURIComponent(m[2]) : null,
    tab: m?.[3] ? 'eval' : 'tree',
  }
}

export function toHash(r: Route): string {
  if (r.view === 'coverage') return r.cwd ? `#/coverage/${encodeURIComponent(r.cwd)}` : '#/coverage'
  if (r.view === 'versions') {
    const base = r.cwd ? `#/versions/${encodeURIComponent(r.cwd)}` : '#/versions'
    return r.cwd && r.a !== null && r.b !== null ? `${base}?a=${r.a}&b=${r.b}` : base
  }
  if (!r.sessionId) return '#/'
  const s = `#/s/${encodeURIComponent(r.sessionId)}`
  if (r.tab === 'eval') return `${s}/eval`
  return r.spanId ? `${s}/span/${encodeURIComponent(r.spanId)}` : s
}

// navigate() uses the History API, which does not fire hashchange, so
// `external` changes only for loads, back/forward and pasted links: the
// moments the view should center on the linked span.
export function useRoute() {
  const [route, setRoute] = useState(() => parseHash(location.hash))
  const [external, setExternal] = useState(0)
  useEffect(() => {
    const onHash = () => {
      setRoute(parseHash(location.hash))
      setExternal((n) => n + 1)
    }
    window.addEventListener('hashchange', onHash)
    window.addEventListener('popstate', onHash)
    return () => {
      window.removeEventListener('hashchange', onHash)
      window.removeEventListener('popstate', onHash)
    }
  }, [])
  const navigate = (r: Route, replace = false) => {
    history[replace ? 'replaceState' : 'pushState'](null, '', toHash(r))
    setRoute(r)
  }
  return { route, navigate, external }
}
