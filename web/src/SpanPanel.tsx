import { statusLabel } from './format'
import type { Span } from './types'

export default function SpanPanel({ span, onClose }: { span: Span; onClose: () => void }) {
  return (
    <aside className="span-panel">
      <header>
        <div>
          <div className="panel-title">{span.name}</div>
          <div className="panel-sub">
            {span.kind} · {statusLabel[span.status]}
          </div>
        </div>
        <button onClick={onClose} aria-label="閉じる">
          ×
        </button>
      </header>
      <pre>{JSON.stringify(span, null, 2)}</pre>
    </aside>
  )
}
