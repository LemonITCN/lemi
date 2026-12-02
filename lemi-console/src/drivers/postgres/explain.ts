// PostgreSQL EXPLAIN (FORMAT JSON) → 执行计划树（与 lib/explain.ts 的 PlanNode 相同，ExplainTree 直接画）。纯函数。
import type { PlanNode } from '@/lib/explain'

function num(v: any): string {
  if (v === undefined || v === null) return ''
  return typeof v === 'number' && !Number.isInteger(v) ? String(Math.round(v * 100) / 100) : String(v)
}

function node(p: any): PlanNode {
  const type = String(p['Node Type'] || '?')
  const rel = p['Relation Name'] as string | undefined
  let label = type
  if (p['Join Type'] && /Join|Nested Loop/.test(type)) label = `${p['Join Type']} ${type}`
  if (rel) label += ` · ${p['Schema'] ? p['Schema'] + '.' : ''}${rel}${p['Alias'] && p['Alias'] !== rel ? ' ' + p['Alias'] : ''}`
  else if (p['CTE Name']) label += ` · ${p['CTE Name']}`
  else if (p['Function Name']) label += ` · ${p['Function Name']}()`
  if (p['Subplan Name']) label = `${p['Subplan Name']}: ${label}`
  const n: PlanNode = { kind: rel ? 'table' : 'op', label, stats: [], children: [], warn: [] }
  if (p['Index Name']) n.stats.push(['key', p['Index Name']])
  if (p['Total Cost'] !== undefined) n.stats.push(['cost', num(p['Startup Cost']) + '..' + num(p['Total Cost'])])
  if (p['Plan Rows'] !== undefined) n.stats.push(['rows', num(p['Plan Rows'])])
  if (p['Actual Rows'] !== undefined) n.stats.push(['actual_rows', num(p['Actual Rows'])])
  if (p['Actual Total Time'] !== undefined) n.stats.push(['time', num(p['Actual Total Time']) + ' ms'])
  if (p['Actual Loops'] !== undefined && p['Actual Loops'] !== 1) n.stats.push(['loops', num(p['Actual Loops'])])
  if (p['Sort Key']) n.stats.push(['sort_key', [].concat(p['Sort Key']).join(', ')])
  if (p['Group Key']) n.stats.push(['group_key', [].concat(p['Group Key']).join(', ')])
  if (p['Rows Removed by Filter'] !== undefined) n.stats.push(['removed', num(p['Rows Removed by Filter'])])
  const cond = p['Index Cond'] || p['Hash Cond'] || p['Merge Cond'] || p['Join Filter'] || p['Recheck Cond']
  const filter = p['Filter']
  if (cond && filter) n.condition = `${cond} AND ${filter}`
  else if (cond || filter) n.condition = cond || filter
  if (type === 'Seq Scan' && rel) n.warn!.push('full_scan')
  if (/Sort/.test(type) && p['Sort Space Type'] === 'Disk') n.warn!.push('filesort')
  if (p['Hash Batches'] > 1 || p['Temp Written Blocks'] > 0) n.warn!.push('temporary')
  if (!n.warn!.length) delete n.warn
  for (const c of p['Plans'] || []) n.children.push(node(c))
  return n
}

/** PostgreSQL EXPLAIN (FORMAT JSON) 的结果（字符串或已解析）→ 计划树；不是 PostgreSQL 计划时返回空数组。 */
export function pgPlan(input: string | any[]): PlanNode[] {
  let j: any = input
  if (typeof input === 'string') {
    try { j = JSON.parse(input) } catch { return [] }
  }
  if (!Array.isArray(j)) return []
  const out: PlanNode[] = []
  for (const q of j) {
    if (!q || typeof q !== 'object' || !q.Plan) continue
    const root = node(q.Plan)
    if (q['Planning Time'] !== undefined) root.stats.push(['planning', num(q['Planning Time']) + ' ms'])
    if (q['Execution Time'] !== undefined) root.stats.push(['execution', num(q['Execution Time']) + ' ms'])
    out.push(root)
  }
  return out
}
