import { Handle, Position, useUpdateNodeInternals, type Node, type NodeProps } from '@xyflow/react'
import { memo, useEffect } from 'react'
import { durationMs, formatDuration, spanDetail, statusLabel } from './format'
import { rowHandle, type AgentBlock } from './layout'
import type { Span } from './types'

export type AgentNodeData = {
  block: AgentBlock
  cwd: string
  selectedSpanId: string | null
  fresh: ReadonlySet<string>
  onSelect: (spanId: string) => void
}
export type AgentFlowNode = Node<AgentNodeData, 'agent'>

function StatusMark({ span }: { span: Span }) {
  return <span className={`status status-${span.status}`} title={statusLabel[span.status]} />
}

function KindBadge({ span }: { span: Span }) {
  if (span.kind !== 'skill') return <span className="badge badge-tool">ツール</span>
  return span.trigger === 'slash' ? (
    <span className="badge badge-slash">skill · slash</span>
  ) : (
    <span className="badge badge-model">skill · 自動（Claude判断）</span>
  )
}

const INDENT = 16

function Row({ span, depth, data }: { span: Span; depth: number; data: AgentNodeData }) {
  const cls = [
    'row',
    span.kind === 'skill' ? `row-skill row-${span.trigger ?? 'model'}` : '',
    span.status === 'error' ? 'row-error' : '',
    data.selectedSpanId === span.id ? 'selected' : '',
    data.fresh.has(span.id) ? 'fresh' : '',
  ].join(' ')
  const detail = spanDetail(span, data.cwd)
  const name = span.kind === 'skill' && span.trigger === 'slash' ? `/${span.name}` : span.name
  return (
    <div
      className={cls}
      style={depth ? { paddingLeft: 12 + depth * INDENT } : undefined}
      onClick={() => data.onSelect(span.id)}
      title={detail || name}
    >
      <StatusMark span={span} />
      <KindBadge span={span} />
      <span className="row-name">{name}</span>
      <span className="row-detail">{detail}</span>
      <span className="row-dur">{span.trigger === 'slash' ? '' : formatDuration(durationMs(span))}</span>
      {span.name === 'Agent' || span.name === 'Task' ? (
        <Handle type="source" position={Position.Right} id={rowHandle(span.id)} className="handle-row" isConnectable={false} />
      ) : null}
    </div>
  )
}

function AgentNode({ id, data }: NodeProps<AgentFlowNode>) {
  const { block } = data
  const span = block.span
  const updateNodeInternals = useUpdateNodeInternals()
  const handleKey = block.rows.filter((r) => r.name === 'Agent' || r.name === 'Task').map((r) => r.id).join()
  useEffect(() => updateNodeInternals(id), [id, handleKey, updateNodeInternals])

  const cls = [
    'agent-node',
    block.isMain ? 'agent-main' : '',
    data.selectedSpanId === span.id ? 'selected' : '',
    data.fresh.has(span.id) ? 'fresh' : '',
  ].join(' ')
  return (
    <div className={cls}>
      <Handle type="target" position={Position.Left} id="in" className="handle-in" isConnectable={false} />
      <div className="agent-header" onClick={() => data.onSelect(span.id)}>
        <StatusMark span={span} />
        <div className="agent-title">
          <div className="agent-name">{block.isMain ? 'メインエージェント' : span.name}</div>
          <div className="agent-sub">
            {block.isMain ? 'main' : `サブエージェント · ${span.agent_id.slice(0, 8)}`} · {statusLabel[span.status]}
          </div>
        </div>
        <span className="row-dur">{formatDuration(durationMs(span))}</span>
        <Handle type="source" position={Position.Right} id="header" className="handle-row" isConnectable={false} />
      </div>
      {block.rows.length === 0 ? (
        <div className="row row-empty">まだ呼び出しはありません</div>
      ) : (
        block.rows.map((r) => <Row key={r.id} span={r} depth={block.depth.get(r.id) ?? 0} data={data} />)
      )}
    </div>
  )
}

export default memo(AgentNode)
