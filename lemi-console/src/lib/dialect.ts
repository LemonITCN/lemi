// 按连接取 SQL 方言（驱动 query_language 为 sql:mysql / sql:sqlite / sql:postgres）、数据模型、查询语言与能力判断。
import { useConns, type Conn } from '@/stores/conns'
import type { Dialect } from './sql'

export function dialectOf(c: Conn | undefined | null): Dialect {
  if (!c) return 'mysql'
  const ql = useConns().driver(c.driver)?.query_language || ''
  if (ql === 'sql:sqlite' || c.driver === 'sqlite') return 'sqlite'
  if (ql === 'sql:postgres' || c.driver === 'postgres') return 'postgres'
  return 'mysql'
}

/** 连接是否具备某能力（驱动能力清单）。 */
export function hasCap(c: Conn | undefined | null, cap: string): boolean {
  if (!c) return false
  return !!useConns().driver(c.driver)?.capabilities.includes(cap)
}

/** 数据模型：relational | document | keyvalue | search（驱动描述还没取到时按关系库）。 */
export function modelOf(c: Conn | undefined | null): string {
  if (!c) return 'relational'
  const d = useConns().driver(c.driver)
  return d?.model || d?.category || 'relational'
}

/** 是否关系库（走 SQL、TableInfo、关系库专用的设计器 / DDL / ER 图）。 */
export function isRelational(c: Conn | undefined | null): boolean { return modelOf(c) === 'relational' }

/** 查询语言：sql:mysql | sql:sqlite | sql:postgres | mongo | redis | es。 */
export function languageOf(c: Conn | undefined | null): string {
  if (!c) return 'sql:mysql'
  const d = useConns().driver(c.driver)
  return d?.console?.language || d?.query_language || (c.driver === 'sqlite' ? 'sql:sqlite' : 'sql:mysql')
}

/** 是否有 catalog 层（PostgreSQL：catalog 是数据库，库是模式）。 */
export function hasCatalogs(c: Conn | undefined | null): boolean {
  if (!c) return false
  return !!useConns().driver(c.driver)?.levels?.catalog
}

/** 连接可写（不是只读连接、也不是只读成员）。 */
export function canWriteConn(c: Conn | undefined | null): boolean { return !!c && !c.read_only && c.access !== 'read' }
