import { describe, expect, it } from 'vitest'
import { readWebFile } from '@/testing/sources'

// 1280px viewport minus sidebar 248, page and card paddings 32 each, borders 2 and a 17px scrollbar.
const TABLE_WIDTH_AT_1280 = 1280 - 248 - 32 - 32 - 2 - 17

describe('table layout', () => {
  it.each(['src/components/AccountsTable.vue', 'src/views/ApiKeysView.vue'])(
    'fits %s at 1280px so the fixed actions column covers nothing',
    (path) => {
      const columns = readWebFile(path).match(/<el-table-column [^\n]*>/g) ?? []
      const widths = columns.map((tag) => Number(/(?:min-)?width="(\d+)"/.exec(tag)?.[1]))
      expect(widths).toHaveLength(7)
      expect(widths.reduce((sum, width) => sum + width, 0)).toBeLessThanOrEqual(TABLE_WIDTH_AT_1280)
    }
  )
})
