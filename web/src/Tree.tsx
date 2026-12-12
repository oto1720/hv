import { Background, Controls, ReactFlow, useReactFlow, type Edge } from '@xyflow/react'
import { useEffect, useMemo, useRef, useState } from 'react'
import AgentNode, { type AgentFlowNode } from './AgentNode'
import type { Graph } from './layout'

const nodeTypes = { agent: AgentNode }

interface Props {
  graph: Graph
  cwd: string
  selectedSpanId: string | null
  fresh: ReadonlySet<string>
  onSelect: (spanId: string) => void
  centerOn: string | null
  onCentered: () => void
}

export default function Tree({ graph, cwd, selectedSpanId, fresh, onSelect, centerOn, onCentered }: Props) {
  const rf = useReactFlow()
  // A deep link at mount wins over fitView, which would run after it.
  const [fitOnMount] = useState(() => centerOn === null)

  const nodes = useMemo<AgentFlowNode[]>(
    () =>
      graph.nodes.map((n) => ({
        id: n.block.id,
        type: 'agent',
        position: { x: n.x, y: n.y },
        data: { block: n.block, cwd, selectedSpanId, fresh, onSelect },
        draggable: false,
      })),
    [graph, cwd, selectedSpanId, fresh, onSelect],
  )
  const edges = useMemo<Edge[]>(
    () =>
      graph.edges.map((e) => ({
        id: e.id,
        source: e.source,
        sourceHandle: e.sourceHandle,
        target: e.target,
        targetHandle: 'in',
        animated: e.running,
        className: e.orphan ? 'edge-orphan' : undefined,
        label: e.orphan ? '親未確定' : undefined,
      })),
    [graph],
  )

  // Follow the live graph (refit as it grows) until the user pans or zooms,
  // or a deep link takes the camera.
  const follow = useRef(fitOnMount)
  useEffect(() => {
    if (!follow.current) return
    const timer = setTimeout(() => follow.current && void rf.fitView({ maxZoom: 1, duration: 300 }), 50)
    return () => clearTimeout(timer)
  }, [graph, rf])

  useEffect(() => {
    if (!centerOn) return
    const p = graph.locate(centerOn)
    if (!p) return // not arrived yet; retry when the graph changes
    follow.current = false
    void rf.setCenter(p.x, p.y, { zoom: 1, duration: 300 })
    onCentered()
  }, [centerOn, graph, rf, onCentered])

  return (
    <ReactFlow
      nodes={nodes}
      edges={edges}
      nodeTypes={nodeTypes}
      forceColorMode="light"
      fitView={fitOnMount}
      fitViewOptions={{ maxZoom: 1 }}
      minZoom={0.2}
      nodesDraggable={false}
      nodesConnectable={false}
      elementsSelectable={false}
      onMoveStart={(event) => {
        if (event) follow.current = false
      }}
    >
      <Background gap={24} />
      <Controls showInteractive={false} />
    </ReactFlow>
  )
}
