import { useEffect, useState } from 'react'
import { NotFoundError, type Source } from './api'
import { applyDelta, fromSnapshot, type Live } from './live'
import type { Delta } from './types'

export type LiveState =
  | { kind: 'loading' }
  | { kind: 'ready'; live: Live }
  | { kind: 'notFound' }
  | { kind: 'error'; message: string }

const FRESH_MS = 2500

// Subscribes first, then fetches the snapshot on every stream open (first
// connect and each reconnect). Deltas that arrive while the fetch is in
// flight are buffered and applied after it, so nothing falls in the gap.
export function useLiveSession(source: Source, sessionId: string | null) {
  const [state, setState] = useState<LiveState>({ kind: 'loading' })
  const [fresh, setFresh] = useState<ReadonlySet<string>>(new Set())

  useEffect(() => {
    if (!sessionId) return
    setState({ kind: 'loading' })
    setFresh(new Set())
    let live: Live | null = null
    let buffer: Delta[] | null = null // non-null while a snapshot fetch is in flight
    let gen = 0
    let disposed = false
    const timers: number[] = []

    const markFresh = (ids: string[]) => {
      if (!ids.length) return
      setFresh((prev) => new Set([...prev, ...ids]))
      timers.push(
        setTimeout(() => setFresh((prev) => new Set([...prev].filter((id) => !ids.includes(id)))), FRESH_MS),
      )
    }

    const load = async () => {
      const mine = ++gen
      buffer = []
      try {
        const snap = await source.getSession(sessionId)
        if (disposed || mine !== gen) return
        let next = fromSnapshot(snap)
        for (const d of buffer) next = applyDelta(next, d)
        buffer = null
        live = next
        setState({ kind: 'ready', live })
      } catch (e) {
        if (disposed || mine !== gen) return
        buffer = null
        setState(e instanceof NotFoundError ? { kind: 'notFound' } : { kind: 'error', message: String(e) })
      }
    }

    const unsubscribe = source.subscribe(sessionId, {
      onOpen: () => void load(),
      onDelta: (d) => {
        if (d.session_id !== sessionId) return
        if (buffer) return void buffer.push(d)
        if (!live) return
        const prev = live
        live = applyDelta(prev, d)
        markFresh((d.spans ?? []).filter((s) => !prev.spans.has(s.id)).map((s) => s.id))
        setState({ kind: 'ready', live })
      },
    })
    return () => {
      disposed = true
      unsubscribe()
      timers.forEach(clearTimeout)
    }
  }, [source, sessionId])

  return { state, fresh }
}
