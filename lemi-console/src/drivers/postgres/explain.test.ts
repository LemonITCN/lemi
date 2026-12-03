import { describe, expect, it } from 'vitest'
import { pgPlan } from './explain'

describe('PostgreSQL 执行计划', () => {
  it('嵌套节点与全表扫描', () => {
    const plan = JSON.stringify([{
      Plan: {
        'Node Type': 'Hash Join', 'Join Type': 'Inner', 'Startup Cost': 1.5, 'Total Cost': 40.25, 'Plan Rows': 10, 'Hash Cond': '(a.id = b.a_id)',
        Plans: [
          { 'Node Type': 'Seq Scan', 'Relation Name': 'a', Schema: 'public', Alias: 'a', 'Total Cost': 10, 'Plan Rows': 100, Filter: '(x > 1)' },
          { 'Node Type': 'Index Scan', 'Relation Name': 'b', Alias: 'b', 'Index Name': 'b_pkey', 'Index Cond': '(id = 1)', 'Total Cost': 8.3, 'Plan Rows': 1 },
        ],
      },
      'Planning Time': 0.123, 'Execution Time': 1.5,
    }])
    const [root] = pgPlan(plan)
    expect(root.label).toBe('Inner Hash Join')
    expect(root.condition).toBe('(a.id = b.a_id)')
    expect(root.children).toHaveLength(2)
    expect(root.children[0].label).toBe('Seq Scan · public.a')
    expect(root.children[0].warn).toEqual(['full_scan'])
    expect(root.children[1].stats.find((s) => s[0] === 'key')?.[1]).toBe('b_pkey')
    expect(root.stats.find((s) => s[0] === 'execution')?.[1]).toBe('1.5 ms')
  })
  it('不是 PostgreSQL 计划', () => {
    expect(pgPlan('{"query_block": {}}')).toEqual([])
    expect(pgPlan('not json')).toEqual([])
  })
})
