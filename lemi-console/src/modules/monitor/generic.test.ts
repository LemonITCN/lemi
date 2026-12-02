import { describe, expect, it } from 'vitest'
import { formatCell, formatMetric, groupCharts, metricPoint, numericColumn, type MetricDef } from './generic'

const defs: MetricDef[] = [
  { key: 'ops', label: '操作', label_en: 'Ops', unit: 'ops', rate: true, chart: 'ops' },
  { key: 'docs', label: '文档数', label_en: 'Docs', unit: 'count', chart: 'docs' },
]

describe('指标取样', () => {
  it('计数器按相邻两次的差值算每秒速率，普通指标取当前值', () => {
    const a = { at: 1000, values: { ops: '100', docs: '3' } }
    const b = { at: 6000, values: { ops: '150', docs: '4' } }
    expect(metricPoint(null, a, defs).values).toEqual({ ops: null, docs: 3 })
    expect(metricPoint(a, b, defs)).toEqual({ at: 6000, values: { ops: 10, docs: 4 } })
  })
  it('计数器变小（重启）或取不到值时为空', () => {
    const a = { at: 1000, values: { ops: '100', docs: '3' } }
    expect(metricPoint(a, { at: 2000, values: { ops: '5', docs: 'x' } }, defs).values).toEqual({ ops: null, docs: null })
    expect(metricPoint(a, { at: 1000, values: { ops: '200' } }, defs).values.ops).toBeNull()
  })
})

describe('按图分组', () => {
  it('同名的画在一张图里，每张最多两条', () => {
    const d = (key: string, chart?: string): MetricDef => ({ key, label: key, label_en: key, unit: 'count', chart })
    const g = groupCharts([d('a', 'x'), d('b', 'y'), d('c', 'x'), d('e', 'x'), d('f')])
    expect(g.map((list) => list.map((m) => m.key))).toEqual([['a', 'c'], ['b'], ['e'], ['f']])
  })
})

describe('格式化', () => {
  it('指标值按单位', () => {
    expect(formatMetric({ unit: 'ops', rate: true }, 12.5)).toBe('12.5/s')
    expect(formatMetric({ unit: 'count' }, 1284)).toBe('1.3K')
    expect(formatMetric({ unit: 'bytes' }, 2048)).toBe('2.0 KB')
    expect(formatMetric({ unit: 'bytes_rate' }, 2048)).toBe('2.0 KB/s')
    expect(formatMetric({ unit: 'percent' }, 99.5)).toBe('99.5%')
    expect(formatMetric({ unit: 'ms' }, 850)).toBe('850 ms')
    expect(formatMetric({ unit: 'count' }, null)).toBe('—')
  })
  it('表格单元格按列类型', () => {
    expect(formatCell('bytes', '1048576')).toBe('1.0 MB')
    expect(formatCell('ms', 1500)).toBe('1.50 s')
    expect(formatCell('string', null)).toBe('—')
    expect(formatCell(undefined, { a: 1 })).toBe('{"a":1}')
    expect(numericColumn('int')).toBe(true)
    expect(numericColumn('text')).toBe(false)
  })
})
