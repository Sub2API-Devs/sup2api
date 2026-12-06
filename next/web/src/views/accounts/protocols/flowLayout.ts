// Layout of the protocol flow on a wide screen (DESIGN-2026-12-05-PROTOCOL-FLOW §2.1):
// its columns, the rows of its entries and where its links run. An entry's
// open models panel moves the rows below it down by its height.

/** The columns: entries, links, the common protocol, links, the exit. */
export const FLOW_COLUMNS = 'minmax(0,28rem) minmax(2rem,1fr) 6.5rem minmax(2rem,1fr) 14rem'
/** Height of an entry's row, px. */
export const FLOW_ROW = 44
/**
 * The grid of the entries: one column no wider than the flow's (a node's
 * badges never push it over the links), rows of FLOW_ROW, taller with a
 * panel; `--flow-row` is the height of a node's own line.
 */
export const FLOW_ENTRIES = { gridTemplateColumns: 'minmax(0,1fr)', gridAutoRows: `minmax(${FLOW_ROW}px,auto)`, '--flow-row': `${FLOW_ROW}px` }
/** Least height of a flow, px: the exit fits. */
const FLOW_MIN_HEIGHT = 76
/** Width of the drawing of a column of links, stretched to the column. */
const LINK_WIDTH = 40

/** A link between two heights of the flow, px from its top. */
export interface FlowLink {
  key: string
  from: number
  to: number
  /** Drawn in the accent colour: something open runs along it. */
  on: boolean
  /** Drawn dashed: its entry is not ticked. */
  dashed?: boolean
}

/** The models panel open under the converted entry `entry`, `height` px tall. */
export interface FlowPanel {
  entry: number
  height: number
}
const NO_PANEL: FlowPanel = { entry: Infinity, height: 0 }

/** Where the rows of a flow are with `converted` entries under the one passed through. */
export function flowGeometry(converted: number, panel: FlowPanel = NO_PANEL) {
  const height = Math.max(FLOW_ROW * (1 + converted) + panel.height, FLOW_MIN_HEIGHT)
  return {
    height,
    /** The entry passed through: the first row. */
    direct: FLOW_ROW / 2,
    /** The common protocol: across from the middle of the converted entries. */
    hub: FLOW_ROW + (converted * FLOW_ROW + panel.height) / 2,
    exit: height / 2,
    /** The i-th converted entry. */
    entry: (i: number) => FLOW_ROW * (i + 1.5) + (i > panel.entry ? panel.height : 0)
  }
}

/** The drawing of a column of links: its view box and a curve per link. */
export function linkDrawing(links: readonly FlowLink[], height: number) {
  const mid = LINK_WIDTH / 2
  const path = ({ from, to }: FlowLink) => `M0 ${from} C${mid} ${from} ${mid} ${to} ${LINK_WIDTH} ${to}`
  return { viewBox: `0 0 ${LINK_WIDTH} ${height}`, paths: links.map(l => ({ ...l, d: path(l) })) }
}
