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
//   - browseTemplate：可选，表格页「在控制台打开」生成的查询（例如 db.<集合>.find(<过滤器>)），没有时打开空白控制台。
import type { Extension } from '@codemirror/state'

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
  /** 表格页「在控制台打开」的查询模板（filter 是表格页当前的筛选条件，按该模型的写法） */
  browseTemplate?: (table: string, filter: string) => string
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
