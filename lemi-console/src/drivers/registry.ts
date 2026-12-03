// 查询语言注册表（docs/drivers.md §6、§11）：控制台按连接驱动的 query_language（sql:mysql、sql:sqlite、sql:postgres、mongo、redis、es）
// 取编辑器语言扩展、语句切分、光标所在语句、格式化与占位示例。每个驱动在 src/drivers/<驱动 id>/index.ts 里调用 registerLanguage 登记，
// src/drivers/index.ts 统一加载；没有登记的语言按纯文本处理（整段作为一条语句）。
//
// 给驱动负责人：
//   - extension(schema)：CodeMirror 语言扩展；schema 是 GET /databases/{db}/completion 的结构快照（表 / 集合 → 列 / 字段），用来做补全。
//   - split / statementAt：规则要与服务端 internal/sqlsplit 对这门语言的切分一致（做不到完全一致时宁可少切，服务端会再切一次）；
//     偏移是 JS 字符串下标（UTF-16），text.slice(start, end) === 语句文本。下面的 splitLines / splitBlocks / splitByLead / pickAt 可直接用。
//   - format：可选，没有时控制台不显示格式化按钮；可以是异步的（按需加载格式化库）。
//   - sql：是 SQL 语言时为 true（生产库危险语句确认只对 SQL 做）。
//   - danger：可选，返回一条语句需要用户确认的原因（例如删除索引、清空库），空串表示不需要；控制台在任何环境执行前都先确认。
//   - browseTemplate：可选，表格页「在控制台打开」生成的查询（例如 db.<集合>.find(<过滤器>)），没有时打开空白控制台。
//   - docView：可选，控制台里文档类结果默认的视图（table | json | tree），没有时为表格。
// 驱动特有的界面用 registerDriverUI 登记（结构页、对象树菜单与动作、节点显示名、表格 / 控制台结果的行菜单、表格页的专用视图、
// 监控分区的专用面板），见文件末尾。
import { defineAsyncComponent, type Component } from 'vue'
import type { Extension } from '@codemirror/state'
import type { MenuItem } from '@/components/ui/Menu.vue'
import type { Conn } from '@/stores/conns'
import type { ActionField, LevelRef, NavNode } from '@/lib/nav'
import type { Cell } from '@/lib/meta'

export interface Statement {
  text: string
  /** 语句第一行的行号（从 1 开始） */
  startLine: number
  start: number
  end: number
  /** 是否以分隔符结束（SQL 用，其他语言可省略） */
  terminated?: boolean
}

export interface LanguageSpec {
  /** 编辑器语言扩展；schema 为结构快照 { 表或集合: [列或字段] } */
  extension: (schema?: Record<string, string[]>) => Extension
  /** 把文本切成语句 */
  split: (text: string) => Statement[]
  /** 光标所在的语句（执行按钮、执行计划用） */
  statementAt: (text: string, cursor: number) => Statement | undefined
  /** 格式化（可选，可异步） */
  format?: (text: string) => string | Promise<string>
  /** 编辑器占位里的示例（驱动描述里的 console.example 优先） */
  example?: string
  /** SQL 语言 */
  sql?: boolean
  /** 需要用户确认才执行的语句：返回原因（显示在确认框里），不需要时返回空串 */
  danger?: (stmt: string) => string
  /** 表格页「在控制台打开」的查询模板（filter 是表格页当前的筛选条件，按该模型的写法） */
  browseTemplate?: (table: string, filter: string) => string
  /** 控制台里文档类结果默认的视图（标签页记住的选择优先） */
  docView?: 'table' | 'json' | 'tree'
}

const langs = new Map<string, LanguageSpec>()

/** 登记一门查询语言（同名后登记的覆盖先登记的）。 */
export function registerLanguage(lang: string, spec: LanguageSpec) {
  langs.set(lang, spec)
}

/** 是否已登记。 */
export function hasLanguage(lang: string | undefined): boolean {
  return !!lang && langs.has(lang)
}

/** 已登记的语言（调试与测试用）。 */
export function registeredLanguages(): string[] {
  return [...langs.keys()].sort()
}

/** 纯文本：没有高亮与补全，整段作为一条语句。 */
export const plainLanguage: LanguageSpec = {
  extension: () => [],
  split: (text) => splitWhole(text),
  statementAt: (text, cursor) => pickAt(splitWhole(text), text, cursor),
}

/** 取某门语言；没有登记时返回纯文本。 */
export function languageFor(lang: string | undefined): LanguageSpec {
  return (lang && langs.get(lang)) || plainLanguage
}

// ---------- 通用切分工具（各驱动按需取用） ----------

interface Line { s: number; text: string; no: number }

function linesOf(src: string): Line[] {
  const out: Line[] = []
  let s = 0
  let no = 1
  for (;;) {
    let e = src.indexOf('\n', s)
    const last = e < 0
    if (last) e = src.length
    const ce = e > s && src[e - 1] === '\r' ? e - 1 : e
    out.push({ s, text: src.slice(s, ce), no })
    if (last) return out
    s = e + 1
    no++
  }
}

/** 一行去掉首尾空白后的起止偏移。 */
function trimmed(l: Line): { start: number; end: number } {
  const lead = l.text.length - l.text.trimStart().length
  return { start: l.s + lead, end: l.s + l.text.trimEnd().length }
}

function stmt(src: string, start: number, end: number, line: number): Statement {
  return { text: src.slice(start, end), startLine: line, start, end }
}

const isComment = (t: string, comments: string[]) => comments.some((c) => t.startsWith(c))

/** 整段：全文（去掉首尾空白）作为一条语句。 */
export function splitWhole(src: string): Statement[] {
  const lines = linesOf(src).filter((l) => l.text.trim())
  if (!lines.length) return []
  return [stmt(src, trimmed(lines[0]).start, trimmed(lines[lines.length - 1]).end, lines[0].no)]
}

/** 按空行分段：连续的非空行是一条语句；comments 为整行注释的前缀（注释行不单独成句）。 */
export function splitBlocks(src: string, comments: string[] = []): Statement[] {
  const out: Statement[] = []
  let cur: { start: number; end: number; line: number } | null = null
  for (const l of linesOf(src)) {
    const t = l.text.trim()
    if (!t) {
      if (cur) out.push(stmt(src, cur.start, cur.end, cur.line))
      cur = null
      continue
    }
    if (isComment(t, comments)) continue
    const r = trimmed(l)
    if (cur) cur.end = r.end
    else cur = { start: r.start, end: r.end, line: l.no }
  }
  if (cur) out.push(stmt(src, cur.start, cur.end, cur.line))
  return out
}

/** 按行：一行一条（空行与注释行跳过）；continuation 时行末的反斜杠把下一行接上来。 */
export function splitLines(src: string, opts: { comments?: string[]; continuation?: boolean } = {}): Statement[] {
  const out: Statement[] = []
  const comments = opts.comments || []
  let cur: { start: number; end: number; line: number } | null = null
  for (const l of linesOf(src)) {
    const t = l.text.trim()
    const r = trimmed(l)
    if (!cur) {
      if (!t || isComment(t, comments)) continue
      cur = { start: r.start, end: r.end, line: l.no }
    } else if (t) {
      cur.end = r.end
    }
    if (opts.continuation && t.endsWith('\\')) continue
    out.push(stmt(src, cur.start, cur.end, cur.line))
    cur = null
  }
  if (cur) out.push(stmt(src, cur.start, cur.end, cur.line))
  return out
}

/** 按领头行分段：isLead 为真的行开始一条新语句，后面的行（直到下一个领头行）都属于它；空行与注释行不单独成句。 */
export function splitByLead(src: string, isLead: (line: string) => boolean, comments: string[] = []): Statement[] {
  const out: Statement[] = []
  let cur: { start: number; end: number; line: number } | null = null
  for (const l of linesOf(src)) {
    const t = l.text.trim()
    if (!t || isComment(t, comments)) continue
    const r = trimmed(l)
    if (isLead(t) || !cur) {
      if (cur) out.push(stmt(src, cur.start, cur.end, cur.line))
      cur = { start: r.start, end: r.end, line: l.no }
    } else {
      cur.end = r.end
    }
  }
  if (cur) out.push(stmt(src, cur.start, cur.end, cur.line))
  return out
}

/** 光标所在的语句：光标在语句内或紧跟其后的同一行里取这一条；在两条语句之间换了行且后面只有空白时取下一条（同 lib/sqlsplit）。 */
export function pickAt(list: Statement[], src: string, cursor: number): Statement | undefined {
  if (!list.length) return undefined
  let best: Statement | undefined
  for (const s of list) {
    if (cursor >= s.start) best = s
    else break
  }
  if (!best) return list[0]
  const next = list[list.indexOf(best) + 1]
  if (next && cursor > best.end) {
    const between = src.slice(best.end, cursor)
    if (between.includes('\n') && src.slice(cursor, next.start).trim() === '') return next
  }
  return best
}

// ---------- 驱动特有的界面 ----------

/** 对象树节点菜单与动作的上下文（非关系库节点）。 */
export interface DriverNodeContext {
  conn: Conn
  node: NavNode
  /** 节点所在的层 */
  level?: LevelRef
  /** 用户能写这个连接（不是只读连接、也不是只读成员） */
  canWrite: boolean
  /** 用户是连接管理者 */
  canManage: boolean
  /** 动作完成后刷新节点所在的层与节点的下一层 */
  refresh: () => void
}

/** 表格页与控制台结果的行菜单上下文。 */
export interface DriverRowContext {
  conn: Conn
  db: string
  table: string
  catalog?: string
  /** 这一行：列名 → 单元格（原始值，不含未提交的修改） */
  row: Record<string, Cell>
  /** 定位这一行的键列（结果的 editable.key） */
  keyCols: string[]
  /** 结果可以编辑（用户有写权限、会话不是只读） */
  editable: boolean
  /** 修改提交后重新加载结果 */
  reload: () => void
}

export interface DriverUI {
  /** 结构标签的页面（替换通用的只读结构页），props 与结构标签相同：{ tab, active } */
  structure?: () => Promise<{ default: Component }>
  /** 非关系库节点右键菜单的追加项（插在危险操作之前） */
  menu?: (ctx: DriverNodeContext) => MenuItem[]
  /** 接管动作词表里的动作（例如 new_index 用驱动自己的对话框代替通用的参数表单） */
  actions?: Record<string, (ctx: DriverNodeContext) => void>
  /** 表格与控制台结果行菜单的追加项 */
  rowMenu?: (ctx: DriverRowContext) => MenuItem[]
  /** 通用管理动作对话框的参数表单（返回 undefined 时用通用的 actionFields；要整个换掉对话框用 actions） */
  actionFields?: (action: string, node: NavNode) => ActionField[] | undefined
  /** 对象树节点的显示名（返回空时显示 name），例如 Redis 的库节点 name 为 "0"，显示为 db0 */
  label?: (node: NavNode) => string | undefined
  /** 表格标签换成驱动的专用视图（例如 Redis 的键视图），props 与表格标签相同：{ tab, active } */
  dataView?: () => Promise<{ default: Component }>
  /**
   * 通用监控页里换成驱动专用面板的分区：分区 ID → 组件（例如 Redis 的大键分析）。组件收到 connId、connName、
   * section（分区元数据）、active、canManage、prod、mobile、tab。
   */
  monitorPanels?: Record<string, () => Promise<{ default: Component }>>
}

const driverUIs = new Map<string, DriverUI>()
const structureComps = new Map<string, Component>()

/** 登记一个驱动的界面扩展（同一驱动后登记的覆盖先登记的）。 */
export function registerDriverUI(driverId: string, ui: DriverUI) {
  driverUIs.set(driverId, ui)
  structureComps.delete(driverId)
}

/** 取驱动的界面扩展；没有登记时返回 undefined。 */
export function driverUI(driverId: string | undefined): DriverUI | undefined {
  return driverId ? driverUIs.get(driverId) : undefined
}

/** 驱动登记的结构页（异步组件，按驱动缓存，连接列表刷新时不会重新挂载）。 */
export function driverStructure(driverId: string | undefined): Component | undefined {
  const loader = driverUI(driverId)?.structure
  if (!driverId || !loader) return undefined
  let c = structureComps.get(driverId)
  if (!c) {
    c = defineAsyncComponent(loader)
    structureComps.set(driverId, c)
  }
  return c
}

const asyncComps = new Map<() => Promise<{ default: Component }>, Component>()
/** 把组件的加载函数包成异步组件（同一个加载函数只包一次，避免反复重建组件）。 */
export function lazyComponent(loader: () => Promise<{ default: Component }>): Component {
  let c = asyncComps.get(loader)
  if (!c) {
    c = defineAsyncComponent(loader)
    asyncComps.set(loader, c)
  }
  return c
}

/** 驱动登记的表格页专用视图（异步组件）；没有时返回 undefined，用通用表格页。 */
export function driverDataView(driverId: string | undefined): Component | undefined {
  const loader = driverUI(driverId)?.dataView
  return loader ? lazyComponent(loader) : undefined
}

/** 驱动登记的监控分区专用面板（异步组件）；没有时返回 undefined，按通用方式渲染。 */
export function driverMonitorPanel(driverId: string | undefined, section: string): Component | undefined {
  const loader = driverUI(driverId)?.monitorPanels?.[section]
  return loader ? lazyComponent(loader) : undefined
}

/** 对象树节点的显示名（驱动没有登记时返回 undefined，显示节点的 name）。 */
export function navLabelFor(driverId: string | undefined, node: NavNode): string | undefined {
  return driverUI(driverId)?.label?.(node) || undefined
}

/** 库（第二级）的显示名：控制台的库下拉、备份计划的选库等不在对象树里的地方用，规则同 DriverUI.label。 */
export function dbDisplayName(driverId: string | undefined, db: string): string {
  const n: NavNode = { key: db, path: [db], kind: 'database', name: db, icon: 'database', expandable: true, actions: [], ref: { db, type: 'database' } }
  return navLabelFor(driverId, n) || db
}
