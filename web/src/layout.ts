import type { Live } from './live'
import { mainSpanId, type Span } from './types'

// Node geometry. AgentNode's CSS uses the same numbers (see styles.css).
export const NODE_W = 380
export const HEADER_H = 56
export const ROW_H = 32
const NODE_PAD = 8
const COL_GAP = 110
const ROW_GAP = 28

export const nodeHeight = (rows: number) => HEADER_H + Math.max(rows, 1) * ROW_H + NODE_PAD

// One React Flow node per agent span; rows are that agent's tool and skill
// spans in time order, except that a row whose parent is a skill row (a
// call made under that skill's instructions) sits under it, depth deeper.
export interface AgentBlock {
  id: string
  span: Span
  isMain: boolean
  rows: Span[]
  depth: Map<string, number> // row id -> nesting under skill rows
}

export interface GraphNode {
  block: AgentBlock
  x: number
  y: number
}

export interface GraphEdge {
  id: string
  source: string
  sourceHandle: string // "row:<spanId>" or "header"
  target: string
  orphan: boolean // parent Agent tool call not known yet
  running: boolean
}

export interface Graph {
  nodes: GraphNode[]
  edges: GraphEdge[]
  // Canvas point of a span's row (or an agent's header), for centering.
  locate: (spanId: string) => { x: number; y: number } | null
}

export const rowHandle = (spanId: string) => `row:${spanId}`

const t = (iso: string) => Date.parse(iso)
const byStart = (a: Span, b: Span) => t(a.started_at) - t(b.started_at) || a.id.localeCompare(b.id)

interface Link {
  parent: string // parent block id
  rowId: string | null // the Agent tool span that spawned it
}

// nest orders a block's rows depth-first: each row, then the rows whose
// parent it is (skill rows only), each level in time order.
function nest(b: AgentBlock, spans: Live['spans']) {
  b.rows.sort(byStart)
  const inBlock = new Set(b.rows.map((r) => r.id))
  const kids = new Map<string, Span[]>()
  const top: Span[] = []
  for (const r of b.rows) {
    const p = r.parent_id
    if (p && inBlock.has(p) && spans.get(p)?.kind === 'skill') kids.set(p, [...(kids.get(p) ?? []), r])
    else top.push(r)
  }
  const out: Span[] = []
  const walk = (r: Span, d: number) => {
    if (b.depth.has(r.id)) return
    out.push(r)
    b.depth.set(r.id, d)
    for (const k of kids.get(r.id) ?? []) walk(k, d + 1)
  }
  for (const r of top) walk(r, 0)
  b.rows = out
}

export function buildGraph(live: Live, turnId: string | null): Graph {
  const { spans, session } = live
  const mainId = mainSpanId(session.id)
  const blocks = new Map<string, AgentBlock>()
  const addBlock = (span: Span) =>
    blocks.set(span.id, { id: span.id, span, isMain: span.id === mainId, rows: [], depth: new Map() })

  for (const s of spans.values()) if (s.kind === 'agent') addBlock(s)
  // A block's own span can lag behind its children (or never come, for main);
  // synthesize a placeholder so rows always have a home.
  const placeholder = (id: string, agentId: string, startedAt: string): Span => ({
    id,
    session_id: session.id,
    kind: 'agent',
    name: agentId ? agentId.slice(0, 8) : 'main',
    agent_id: agentId,
    started_at: startedAt,
    status: 'running',
  })
  if (!blocks.has(mainId)) addBlock(placeholder(mainId, '', session.started_at))

  const ownerOf = (s: Span): string => {
    if (s.parent_id && spans.get(s.parent_id)?.kind === 'agent') return s.parent_id
    const id = s.agent_id ? `agent:${s.agent_id}` : mainId
    if (!blocks.has(id)) addBlock(placeholder(id, s.agent_id, s.started_at))
    return id
  }
  const rowOwner = new Map<string, string>()
  for (const s of spans.values()) {
    if (s.kind === 'agent') continue
    const owner = ownerOf(s)
    rowOwner.set(s.id, owner)
    blocks.get(owner)!.rows.push(s)
  }
  for (const b of blocks.values()) nest(b, spans)

  const links = new Map<string, Link>()
  for (const b of blocks.values()) {
    if (b.isMain) continue
    const p = b.span.parent_id
    const parentRowOwner = p ? rowOwner.get(p) : undefined
    if (parentRowOwner && parentRowOwner !== b.id) links.set(b.id, { parent: parentRowOwner, rowId: p! })
    else if (p && blocks.has(p) && p !== b.id) links.set(b.id, { parent: p, rowId: null })
    else links.set(b.id, { parent: mainId, rowId: null })
  }
  const children = new Map<string, string[]>()
  for (const [child, l] of links) children.set(l.parent, [...(children.get(l.parent) ?? []), child])

  // Turn filter: keep rows of the turn, every block that has one somewhere
  // below it, and the Agent rows that lead to kept blocks.
  const keptRows = new Set<string>()
  const keptBlocks = new Set<string>()
  const visit = (id: string, seen: Set<string>): boolean => {
    if (seen.has(id)) return false
    seen.add(id)
    const b = blocks.get(id)!
    let keep = b.isMain || turnId === null || b.span.turn_id === turnId
    for (const r of b.rows) {
      if (turnId !== null && r.turn_id !== turnId) continue
      keptRows.add(r.id)
      keep = true
    }
    for (const c of children.get(id) ?? []) {
      if (!visit(c, seen)) continue
      keep = true
      const rowId = links.get(c)!.rowId
      if (rowId) keptRows.add(rowId)
    }
    if (keep) keptBlocks.add(id)
    return keep
  }
  visit(mainId, new Set())

  // Layout: x by depth; y stacks per column, nudged down to sit beside the
  // row that spawned the agent.
  const nodes: GraphNode[] = []
  const edges: GraphEdge[] = []
  const rowY = new Map<string, number>()
  const colBottom: number[] = []
  const place = (id: string, depth: number, wantY: number) => {
    const block = blocks.get(id)!
    const rows = block.rows.filter((r) => keptRows.has(r.id))
    const shown = { ...block, rows }
    const y = Math.max(wantY, colBottom[depth] ?? 0)
    const x = depth * (NODE_W + COL_GAP)
    colBottom[depth] = y + nodeHeight(rows.length) + ROW_GAP
    nodes.push({ block: shown, x, y })
    rowY.set(id, y + HEADER_H / 2)
    rows.forEach((r, i) => rowY.set(r.id, y + HEADER_H + i * ROW_H + ROW_H / 2))

    const kids = (children.get(id) ?? []).filter((c) => keptBlocks.has(c))
    const rowIndex = (c: string) => {
      const rowId = links.get(c)!.rowId
      const i = rowId ? rows.findIndex((r) => r.id === rowId) : -1
      return i < 0 ? Number.MAX_SAFE_INTEGER : i
    }
    kids.sort((a, b) => rowIndex(a) - rowIndex(b) || byStart(blocks.get(a)!.span, blocks.get(b)!.span))
    for (const c of kids) {
      const l = links.get(c)!
      const i = rowIndex(c)
      const orphan = i === Number.MAX_SAFE_INTEGER
      edges.push({
        id: `${id}->${c}`,
        source: id,
        sourceHandle: orphan ? 'header' : rowHandle(l.rowId!),
        target: c,
        orphan,
        running: blocks.get(c)!.span.status === 'running',
      })
      // Line the child's header up with the row that spawned it.
      place(c, depth + 1, orphan ? y : y + HEADER_H + i * ROW_H - (HEADER_H - ROW_H) / 2)
    }
  }
  place(mainId, 0, 0)

  const xOf = new Map(nodes.map((n) => [n.block.id, n.x]))
  return {
    nodes,
    edges,
    locate(spanId) {
      const y = rowY.get(spanId)
      if (y === undefined) return null
      const owner = blocks.has(spanId) ? spanId : rowOwner.get(spanId)!
      return { x: xOf.get(owner)! + NODE_W / 2, y }
    },
  }
}
