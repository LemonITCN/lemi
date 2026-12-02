// 后端表结构与结果集的类型（对应 lemi-service/internal/driver 的 TableInfo、CollectionInfo、Result 等），以及取表结构的小工具。
import { api } from '@/api/client'
import type { ExtCell, JsonCell, NoneCell } from './cells'

export interface ColumnInfo {
  name: string
  type: string
  data_type: string
  kind: string
  nullable: boolean
  default: string | null
  default_is_expr?: boolean
  auto_increment?: boolean
  generated?: string
  generation_expr?: string
  comment?: string
  charset?: string
  collation?: string
  length?: number
  precision?: number
  scale?: number
  unsigned?: boolean
  enum_values?: string[]
  extra?: string
  primary_key?: boolean
  invisible?: boolean
  /** MySQL：ON UPDATE 表达式（例如 CURRENT_TIMESTAMP） */
  on_update?: string
  /** PostgreSQL：identity 列（always / by default）；serial 列的序列 */
  identity?: string
  sequence?: string
}

export interface IndexInfo {
  name: string
  columns: string[]
  lengths?: number[]
  unique: boolean
  primary: boolean
  type?: string
  comment?: string
  /** PostgreSQL：部分索引条件、INCLUDE 列、完整定义、由约束建出（p / u / x） */
  where?: string
  include?: string[]
  definition?: string
  constraint?: string
}

export interface ForeignKeyInfo {
  name: string
  table: string
  columns: string[]
  ref_database: string
  ref_table: string
  ref_columns: string[]
  on_delete?: string
  on_update?: string
  /** PostgreSQL：外键所在表的模式 */
  database?: string
}

/** PostgreSQL 检查约束 / 排除约束 */
export interface CheckInfo { name: string; expr: string; not_valid?: boolean; no_inherit?: boolean; inherited?: boolean }

export interface TableInfo {
  database: string
  name: string
  kind: 'table' | 'view'
  comment?: string
  engine?: string
  charset?: string
  collation?: string
  rows_est?: number
  auto_increment?: number
  columns: ColumnInfo[]
  indexes: IndexInfo[] | null
  foreign_keys: ForeignKeyInfo[] | null
  referenced_by: ForeignKeyInfo[] | null
  triggers: any[] | null
  key: string[] | null
  key_kind?: 'primary' | 'unique' | 'rowid'
  ddl?: string
  options?: Record<string, string>
  without_rowid?: boolean
  /** PostgreSQL */
  tablespace?: string
  partition?: { strategy?: string; key?: string; parent?: string; bound?: string; children?: { name: string; detail?: string; rows?: number }[] }
  inherits?: string[]
  rls?: boolean
  force_rls?: boolean
  policies?: { name: string; command: string; permissive: boolean; roles: string[]; using?: string; with_check?: string }[]
  checks?: CheckInfo[]
  excludes?: CheckInfo[]
}

/** 二进制单元格：base64（超过 64KB 截断，len 为原始字节数）。 */
export interface BinCell { $bin: string; len: number }
/** 被截断的长文本。 */
export interface TruncCell { $trunc: string; len: number }
/** 前端改出来的特殊值。 */
export interface DefaultCell { $default: true }
export interface HexCell { $hex: string }
/** 非关系库：{$json} 嵌套对象 / 数组 / 非字符串标量，{$ext, v} BSON 特殊类型，{$none} 文档没有这个字段（见 lib/cells.ts）。 */
export type Cell = string | null | BinCell | TruncCell | DefaultCell | HexCell | JsonCell | ExtCell | NoneCell

export interface ResultColumn {
  name: string
  type: string
  kind: string
  nullable?: boolean
  table?: string
  db?: string
  origin?: string
  pk?: boolean
}

export interface Editable { ok: boolean; reason?: string; db?: string; table?: string; key?: string[] }

export interface StmtClass { kind: string; keyword: string; returns_rows?: boolean; dangerous?: string }

export interface QueryResult {
  statement: string
  /** doc：命令返回的 JSON（doc 字段）；text：简单文本回复（text 字段） */
  kind: 'rows' | 'exec' | 'error' | 'doc' | 'text'
  columns?: ResultColumn[]
  rows?: Cell[][]
  has_more?: boolean
  affected: number
  last_insert_id?: number
  duration_ms: number
  error?: string
  class?: StmtClass
  editable?: Editable
  /** 行来自文档时为 document（结果区可切换表格 / JSON / 树） */
  model?: string
  doc?: unknown
  text?: string
  /** 表格分页的续取标记（下一页原样传回） */
  cursor?: string
}

/** 非关系库的结构（GET /databases/{db}/tables/{t} 对集合、索引、键的返回）。 */
export interface FieldStat { name: string; types: Record<string, number>; count: number; sample?: Cell }
export interface CollectionIndex { name: string; keys: Record<string, unknown>; unique: boolean; sparse: boolean; ttl: number | null; partial: unknown; options?: unknown }
export interface CollectionInfo {
  kind: string
  name: string
  catalog?: string
  db: string
  fields: FieldStat[]
  sampled?: number
  indexes: CollectionIndex[]
  key?: string[]
  validator?: unknown
  mapping?: unknown
  settings?: unknown
  aliases?: string[]
  stats?: { count: number; size: number; storage_size?: number; index_size?: number }
  comment?: string
  extra?: Record<string, unknown>
}

/** Redis 键视图上方的键信息（/data/query 的 key_info）。 */
export interface KeyInfo { type: string; ttl: number; encoding?: string; memory?: number; length: number; extra?: Record<string, unknown> }

function catalogQuery(catalog?: string) { return catalog ? '?catalog=' + encodeURIComponent(catalog) : '' }

/** 取一张表的完整结构（catalog 只有 PostgreSQL 用）。 */
export async function fetchTable(connId: string, db: string, table: string, catalog?: string): Promise<TableInfo> {
  return api.get(`/connections/${connId}/databases/${encodeURIComponent(db)}/tables/${encodeURIComponent(table)}${catalogQuery(catalog)}`)
}

/** 取非关系库对象（集合、索引、键）的结构。 */
export async function fetchCollection(connId: string, db: string, name: string, catalog?: string): Promise<CollectionInfo> {
  return api.get(`/connections/${connId}/databases/${encodeURIComponent(db)}/tables/${encodeURIComponent(name)}${catalogQuery(catalog)}`)
}

/** 结构快照：表 → 列（编辑器补全用；非关系库为集合 → 字段），按连接、catalog 与库缓存一分钟。 */
const completionCache = new Map<string, { at: number; p: Promise<Record<string, string[]>> }>()
export function fetchCompletion(connId: string, db: string, force = false, catalog = ''): Promise<Record<string, string[]>> {
  const k = connId + '\u0000' + catalog + '\u0000' + db
  const c = completionCache.get(k)
  if (c && !force && Date.now() - c.at < 60_000) return c.p
  const p = api.get(`/connections/${connId}/databases/${encodeURIComponent(db)}/completion${catalogQuery(catalog)}`).then((r) => (r.tables || {}) as Record<string, string[]>)
  p.catch(() => completionCache.delete(k))
  completionCache.set(k, { at: Date.now(), p })
  return p
}

/** 并发受限地依次执行。 */
export async function mapLimit<T, R>(items: T[], limit: number, fn: (x: T, i: number) => Promise<R>): Promise<R[]> {
  const out: R[] = new Array(items.length)
  let next = 0
  async function worker() {
    while (next < items.length) {
      const i = next++
      out[i] = await fn(items[i], i)
    }
  }
  await Promise.all(Array.from({ length: Math.min(limit, items.length) }, worker))
  return out
}

export function formatBytes(n?: number | string | null): string {
  const v0 = typeof n === 'string' ? Number(n) : n
  if (v0 === undefined || v0 === null || !isFinite(v0)) return ''
  const u = ['B', 'KB', 'MB', 'GB', 'TB']
  let i = 0
  let v = v0
  while (Math.abs(v) >= 1024 && i < u.length - 1) { v /= 1024; i++ }
  return (i === 0 ? String(v) : v.toFixed(v < 10 ? 1 : 0)) + ' ' + u[i]
}
