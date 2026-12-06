import { describe, expect, it } from 'vitest'
import { FLOW_ROW, flowGeometry, linkDrawing } from './flowLayout'

describe('the layout of a protocol flow', () => {
  it('puts the entries a row apart, the common protocol across from the converted ones and the exit in the middle', () => {
    const at = flowGeometry(3)
    expect([at.height, at.direct, at.hub, at.exit]).toEqual([4 * FLOW_ROW, FLOW_ROW / 2, 2.5 * FLOW_ROW, 2 * FLOW_ROW])
    expect([0, 1, 2].map(at.entry)).toEqual([1.5, 2.5, 3.5].map(r => r * FLOW_ROW))
  })

  it('moves the rows below an open entry panel down by its height', () => {
    const at = flowGeometry(3, { entry: 0, height: 100 })
    expect(at.height).toBe(4 * FLOW_ROW + 100)
    expect([0, 1, 2].map(at.entry)).toEqual([1.5 * FLOW_ROW, 2.5 * FLOW_ROW + 100, 3.5 * FLOW_ROW + 100])
    expect([at.hub, at.exit]).toEqual([2.5 * FLOW_ROW + 50, 2 * FLOW_ROW + 50])
  })

  it('draws each link from the left edge of its column to the right', () => {
    const { paths } = linkDrawing([{ key: 'a', from: 10, to: 30, on: true }], 60)
    expect(paths[0].d).toMatch(/^M0 10 C.* 30$/)
  })
})
