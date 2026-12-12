import { useEffect, useState } from 'react'

// #/s/<session>[/span/<spanId>] — later phases deep-link to spans with this.
export interface Route {
  sessionId: string | null
  spanId: string | null
}

export function parseHash(hash: string): Route {
  const m = /^#\/s\/([^/]+)(?:\/span\/([^/]+))?/.exec(hash)
  return {
    sessionId: m ? decodeURIComponent(m[1]) : null,
    spanId: m?.[2] ? decodeURIComponent(m[2]) : null,
  }
}

export function toHash(r: Route): string {
  if (!r.sessionId) return '#/'
  const s = `#/s/${encodeURIComponent(r.sessionId)}`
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
