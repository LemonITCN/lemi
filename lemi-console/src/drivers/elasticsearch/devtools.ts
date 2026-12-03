// Elasticsearch / OpenSearch 控制台语言 es 的纯函数：切分、请求行解析、请求体（注释、三引号）、格式化、需要确认的请求、补全上下文。
// 规则与服务端 lemi-service/internal/driver/elasticsearch 一致（docs/drivers/elasticsearch.md §5），
// 切分用例与服务端共用 lemi-service/internal/driver/elasticsearch/testdata/devtools_cases.json。偏移是 JS 字符串下标（UTF-16）。
import type { Statement } from '../registry'

export const METHODS = ['GET', 'POST', 'PUT', 'DELETE', 'HEAD', 'PATCH'] as const

const leadRe = /^(GET|POST|PUT|DELETE|HEAD|PATCH)(\s|$)/i

/** 去掉首尾空白后的一行是不是请求行（方法后跟空白或行尾）。 */
export function isLeadLine(trimmed: string): boolean { return leadRe.test(trimmed) }

const isCommentLine = (t: string) => t.startsWith('#') || t.startsWith('//')

function countTriple(s: string): number {
  let n = 0
  let i = s.indexOf('"""')
  while (i >= 0) {
    n++
    i = s.indexOf('"""', i + 3)
  }
  return n
}

/**
 * 切分（§5.2）：三引号里的行属于当前请求；否则空行与 # / // 注释行跳过，以方法开头的行开始新请求，其他行属于当前请求
 * （还没有请求时自己开始一条）。语句从请求行第一个非空白字符到最后一个属于它的非注释行的最后一个非空白字符。
 */
export function splitES(src: string): Statement[] {
  const out: Statement[] = []
  let cur: { start: number; end: number; line: number } | null = null
  let inTriple = false
  let s = 0
  let no = 1
  for (;;) {
    let e = src.indexOf('\n', s)
    const last = e < 0
    if (last) e = src.length
    const ce = e > s && src[e - 1] === '\r' ? e - 1 : e
    const text = src.slice(s, ce)
    const t = text.trim()
    const start = s + (text.length - text.trimStart().length)
    const end = s + text.trimEnd().length
    let member = false
    if (inTriple) {
      member = true
      if (cur && t) cur.end = end
    } else if (!t || isCommentLine(t)) {
      // 空行、注释行
    } else if (isLeadLine(t)) {
      if (cur) out.push(mk(src, cur))
      cur = { start, end, line: no }
      member = true
    } else {
      if (cur) cur.end = end
      else cur = { start, end, line: no }
      member = true
    }
    if (member && countTriple(text) % 2 === 1) inTriple = !inTriple
    if (last) break
    s = e + 1
    no++
  }
  if (cur) out.push(mk(src, cur))
  return out
}

function mk(src: string, c: { start: number; end: number; line: number }): Statement {
  return { text: src.slice(c.start, c.end), startLine: c.line, start: c.start, end: c.end, terminated: true }
}

// ---------- 请求行 ----------

export interface ParsedRequest {
  method: string
  /** 路径（不含查询串，原样） */
  path: string
  /** 查询串（不含 ?） */
  query: string
  /** 路径按 / 分开并解码的各段（去掉空段） */
  segments: string[]
  /** 请求行之后的全部文本 */
  body: string
}

function safeDecode(s: string): string {
  try { return decodeURIComponent(s) } catch { return s }
}

/** 解析一条请求的请求行；第一行不是 方法 路径 时返回 null。 */
export function parseRequest(text: string): ParsedRequest | null {
  const nl = text.indexOf('\n')
  const first = (nl < 0 ? text : text.slice(0, nl)).replace(/\r$/, '').trim()
  const m = /^(GET|POST|PUT|DELETE|HEAD|PATCH)(?:\s+(\S+))?/i.exec(first)
  if (!m) return null
  let raw = m[2] || ''
  if (raw.startsWith('#') || raw.startsWith('//')) raw = ''
  const q = raw.indexOf('?')
  const path = q < 0 ? raw : raw.slice(0, q)
  return {
    method: m[1].toUpperCase(),
    path,
    query: q < 0 ? '' : raw.slice(q + 1),
    segments: path.split('/').filter(Boolean).map(safeDecode),
    body: nl < 0 ? '' : text.slice(nl + 1),
  }
}

/** 路径各段：开头不以 _ 开头的是索引表达式，第一个以 _ 开头的是接口（7.x 的 _xpack/security/… 按 _security/… 处理）。 */
export function splitPath(segments: string[]): { index: string; api: string[] } {
  let segs = segments
  if (segs[0] === '_xpack' && segs.length > 1) segs = ['_' + segs[1], ...segs.slice(2)]
  if (segs.length && (!segs[0].startsWith('_') || segs[0] === '_all')) return { index: segs[0], api: segs.slice(1) }
  return { index: '', api: segs }
}

/** NDJSON 请求体的接口（每个 JSON 一行）。 */
export function isNdjson(segments: string[]): boolean {
  return segments.some((s) => s === '_bulk' || s === '_msearch')
}

// ---------- 需要确认的请求 ----------

export type DangerKind = '' | 'delete_index' | 'delete_datastream' | 'delete_template' | 'delete_alias' | 'delete_by_query' | 'close_index'
  | 'cluster_settings' | 'security' | 'snapshot'

/** 需要用户确认的请求（任何环境）：删除索引 / 数据流 / 模板 / 别名、按条件删除、关闭索引、改集群设置、安全与快照的写操作。 */
export function dangerOf(text: string): { kind: DangerKind; target: string } {
  const p = parseRequest(text)
  if (!p) return { kind: '', target: '' }
  const { method } = p
  const { index, api } = splitPath(p.segments)
  const a0 = api[0] || ''
  const write = method !== 'GET' && method !== 'HEAD'
  if (!write) return { kind: '', target: '' }
  // 安全：ES 的 _security，OpenSearch 的 _plugins/_security、_opendistro/_security（查询类的 POST 除外）
  const sec = a0 === '_security' || ((a0 === '_plugins' || a0 === '_opendistro') && api[1] === '_security')
  if (sec) {
    const readPost = method === 'POST' && (api.includes('_query') || api.includes('_has_privileges'))
    return readPost ? { kind: '', target: '' } : { kind: 'security', target: api.join('/') }
  }
  if (a0 === '_snapshot') return { kind: 'snapshot', target: api.slice(1).join('/') }
  if (method === 'PUT' && a0 === '_cluster' && api[1] === 'settings') return { kind: 'cluster_settings', target: '' }
  if (method === 'DELETE') {
    if (index && !api.length && p.segments.length === 1) return { kind: 'delete_index', target: index }
    if (index && (a0 === '_alias' || a0 === '_aliases')) return { kind: 'delete_alias', target: api[1] || index }
    if (!index && a0 === '_data_stream' && api[1]) return { kind: 'delete_datastream', target: api[1] }
    if (!index && (a0 === '_index_template' || a0 === '_component_template' || a0 === '_template') && api[1]) return { kind: 'delete_template', target: api[1] }
  }
  if ((method === 'POST' || method === 'PUT') && api.includes('_delete_by_query')) return { kind: 'delete_by_query', target: index || '*' }
  if (method === 'POST' && a0 === '_close') return { kind: 'close_index', target: index }
  return { kind: '', target: '' }
}

// ---------- 请求体：注释与三引号 ----------

/** 请求体里在字符串外面有没有注释（# 、//、/* ）。 */
export function hasComment(body: string): boolean {
  let inStr = false
  for (let i = 0; i < body.length; i++) {
    const c = body[i]
    if (inStr) {
      if (c === '\\') i++
      else if (c === '"') inStr = false
      continue
    }
    if (c === '"') inStr = true
    else if (c === '#') return true
    else if (c === '/' && (body[i + 1] === '/' || body[i + 1] === '*')) return true
  }
  return false
}

// ---------- JSON：保留原文的分词、校验与缩进（数字按原文，不经过 JSON.parse，防止大整数丢精度） ----------

type Tok = { k: 'p' | 's' | 'l'; v: string }

function tokenize(src: string): Tok[] | null {
  const out: Tok[] = []
  let i = 0
  while (i < src.length) {
    const c = src[i]
    if (c === ' ' || c === '\t' || c === '\n' || c === '\r') { i++; continue }
    if ('{}[]:,'.includes(c)) { out.push({ k: 'p', v: c }); i++; continue }
    if (c === '"') {
      let j = i + 1
      for (; j < src.length; j++) {
        if (src[j] === '\\') { j++; continue }
        if (src[j] === '"') break
        if (src[j] === '\n') return null
      }
      if (j >= src.length) return null
      out.push({ k: 's', v: src.slice(i, j + 1) })
      i = j + 1
      continue
    }
    const m = /^(?:-?(?:0|[1-9]\d*)(?:\.\d+)?(?:[eE][+-]?\d+)?|true|false|null)/.exec(src.slice(i, i + 400))
    if (!m) return null
    out.push({ k: 'l', v: m[0] })
    i += m[0].length
  }
  return out
}

type Node = { t: 'obj'; e: [string, Node][] } | { t: 'arr'; e: Node[] } | { t: 'lit'; v: string }

/** 把一段文本解析成若干个 JSON 值；不是合法 JSON 时返回 null。 */
export function parseValues(src: string): Node[] | null {
  const toks = tokenize(src)
  if (!toks) return null
  let i = 0
  const value = (): Node | null => {
    const tk = toks[i]
    if (!tk) return null
    if (tk.k === 's' || tk.k === 'l') { i++; return { t: 'lit', v: tk.v } }
    if (tk.v === '{') {
      i++
      const e: [string, Node][] = []
      if (toks[i]?.v === '}' && toks[i].k === 'p') { i++; return { t: 'obj', e } }
      for (;;) {
        const key = toks[i]
        if (!key || key.k !== 's') return null
        i++
        if (toks[i]?.k !== 'p' || toks[i].v !== ':') return null
        i++
        const v = value()
        if (!v) return null
        e.push([key.v, v])
        const sep = toks[i]
        if (sep?.k === 'p' && sep.v === ',') { i++; continue }
        if (sep?.k === 'p' && sep.v === '}') { i++; return { t: 'obj', e } }
        return null
      }
    }
    if (tk.v === '[') {
      i++
      const e: Node[] = []
      if (toks[i]?.v === ']' && toks[i].k === 'p') { i++; return { t: 'arr', e } }
      for (;;) {
        const v = value()
        if (!v) return null
        e.push(v)
        const sep = toks[i]
        if (sep?.k === 'p' && sep.v === ',') { i++; continue }
        if (sep?.k === 'p' && sep.v === ']') { i++; return { t: 'arr', e } }
        return null
      }
    }
    return null
  }
  const out: Node[] = []
  while (i < toks.length) {
    const v = value()
    if (!v) return null
    out.push(v)
  }
  return out
}

/** 与 JSON.stringify(v, null, 2) 相同的缩进风格，字符串与数字保留原文。 */
export function prettyNode(n: Node, indent = ''): string {
  if (n.t === 'lit') return n.v
  const inner = indent + '  '
  if (n.t === 'arr') {
    if (!n.e.length) return '[]'
    return '[\n' + n.e.map((x) => inner + prettyNode(x, inner)).join(',\n') + '\n' + indent + ']'
  }
  if (!n.e.length) return '{}'
  return '{\n' + n.e.map(([k, v]) => inner + k + ': ' + prettyNode(v, inner)).join(',\n') + '\n' + indent + '}'
}

/** 紧凑形式（NDJSON 一行）。 */
export function compactNode(n: Node): string {
  if (n.t === 'lit') return n.v
  if (n.t === 'arr') return '[' + n.e.map(compactNode).join(',') + ']'
  return '{' + n.e.map(([k, v]) => k + ':' + compactNode(v)).join(',') + '}'
}

/** 格式化一条请求：请求行原样；请求体缩进 2 格（NDJSON 接口每个 JSON 一行）；有注释、三引号或不是合法 JSON 时原样返回。 */
export function formatRequest(text: string): string {
  const nl = text.indexOf('\n')
  if (nl < 0) return text
  const p = parseRequest(text)
  if (!p) return text
  const head = text.slice(0, nl).replace(/\r$/, '')
  const body = text.slice(nl + 1)
  if (!body.trim() || body.includes('"""') || hasComment(body)) return text
  const values = parseValues(body)
  if (!values || !values.length) return text
  const nd = isNdjson(p.segments)
  if (!nd && values.length !== 1) return text
  const eol = text.includes('\r\n') ? '\r\n' : '\n'
  const lines = nd ? values.map(compactNode) : values.map((v) => prettyNode(v))
  return head + eol + lines.join(eol).replace(/\n/g, eol)
}

/** 格式化一段文本：逐条替换请求，请求之间的注释与空行不动。 */
export function formatES(src: string): string {
  const list = splitES(src)
  let out = src
  for (let i = list.length - 1; i >= 0; i--) {
    const s = list[i]
    const f = formatRequest(s.text)
    if (f !== s.text) out = out.slice(0, s.start) + f + out.slice(s.end)
  }
  return out
}

// ---------- 表格页「在控制台打开」 ----------

/** 表格页的筛选条件转成一条 _search 请求：以 { 开头按 Query DSL（只有 query 一个键时取它），否则按 query_string。 */
export function browseRequest(table: string, filter: string): string {
  const f = filter.trim()
  let query: unknown = { match_all: {} }
  if (f.startsWith('{')) {
    try {
      const o = JSON.parse(f)
      query = o && typeof o === 'object' && !Array.isArray(o) && Object.keys(o).length === 1 && 'query' in o ? o.query : o
    } catch {
      return `GET ${table}/_search\n{\n  "query": ${f}\n}`
    }
  } else if (f) {
    query = { query_string: { query: f } }
  }
  return `GET ${table}/_search\n` + JSON.stringify({ query, size: 100 }, null, 2)
}

// ---------- 补全上下文 ----------

export interface CompletionCtx {
  /** method：行首写方法；path：请求行里写路径；key：请求体里写对象的键；value：请求体里写字符串值；none：不补全 */
  kind: 'method' | 'path' | 'key' | 'value' | 'none'
  /** 补全替换的起点 */
  from: number
  /** 已经输入的部分 */
  prefix: string
  /** path：已经写完的各段（不含正在写的这一段） */
  segments?: string[]
  /** 请求路径里的索引表达式（取字段名用） */
  index?: string
  /** key / value：光标在引号里 */
  quoted?: boolean
  /** value：所属的键；key：所在对象的键（上一层） */
  key?: string
}

const NONE = (pos: number): CompletionCtx => ({ kind: 'none', from: pos, prefix: '' })

/** 光标处该补全什么：按光标所在的请求判断方法、路径或请求体里的键与值。 */
export function completionContext(src: string, pos: number): CompletionCtx {
  const lineStart = src.lastIndexOf('\n', pos - 1) + 1
  const before = src.slice(lineStart, pos)
  // 光标所在的请求：开始位置不超过光标的最后一条
  const list = splitES(src.slice(0, pos))
  const st = list.length ? list[list.length - 1] : undefined
  const inStmt = !!st && st.start <= pos
  const stText = inStmt ? src.slice(st!.start, pos) : ''
  if (inStmt && countTriple(stText) % 2 === 1) return NONE(pos)
  const firstNl = stText.indexOf('\n')
  const onLeadLine = inStmt && firstNl < 0 && isLeadLine(stText.trim())
  // 请求行：方法之后是路径
  if (onLeadLine) {
    const m = /^(\s*)(GET|POST|PUT|DELETE|HEAD|PATCH)(\s+)(\S*)$/i.exec(before)
    if (!m) {
      const w = /^\s*([A-Za-z]*)$/.exec(before)
      return w ? { kind: 'method', from: pos - w[1].length, prefix: w[1] } : NONE(pos)
    }
    const path = m[4]
    if (path.includes('?') || path.includes('#')) return NONE(pos)
    const parts = path.split('/')
    const last = parts.pop() || ''
    const segs = parts.filter(Boolean)
    const idx = segs.length && !segs[0].startsWith('_') ? segs[0] : ''
    return { kind: 'path', from: pos - last.length, prefix: last, segments: segs, index: idx }
  }
  // 不在请求里，或者在请求体里但 JSON 还没有打开任何括号：行首可以写方法
  const body = inStmt && firstNl >= 0 ? stText.slice(firstNl + 1) : ''
  const req = inStmt ? parseRequest(src.slice(st!.start, st!.end > pos ? st!.end : pos)) : null
  const index = req ? splitPath(req.segments).index : ''
  const js = scanJSON(body)
  if (js.depth === 0 && !js.inString) {
    const w = /^\s*([A-Za-z]*)$/.exec(before)
    if (w) return { kind: 'method', from: pos - w[1].length, prefix: w[1] }
    return NONE(pos)
  }
  if (!inStmt) return NONE(pos)
  if (js.inString) {
    const prefix = body.slice(js.stringStart + 1)
    if (prefix.includes('\n')) return NONE(pos)
    return { kind: js.expectKey ? 'key' : 'value', from: pos - prefix.length, prefix, quoted: true, index, key: js.expectKey ? js.parentKey : js.lastKey }
  }
  if (js.expectKey) {
    const w = /([A-Za-z_][A-Za-z0-9_.]*)$/.exec(body)
    const prefix = w ? w[1] : ''
    return { kind: 'key', from: pos - prefix.length, prefix, quoted: false, index, key: js.parentKey }
  }
  return NONE(pos)
}

interface JsonScan {
  depth: number
  inString: boolean
  /** 当前字符串（或下一个记号）处在对象的键的位置 */
  expectKey: boolean
  stringStart: number
  /** 最近写完的键（值的位置用） */
  lastKey: string
  /** 所在对象所属的键 */
  parentKey: string
}

/** 扫描请求体到末尾（光标处）：括号深度、是否在字符串里、是键还是值的位置。跳过 # 、//、/* * / 注释。 */
export function scanJSON(body: string): JsonScan {
  const stack: { obj: boolean; key: string; expectKey: boolean }[] = []
  let inString = false
  let stringStart = -1
  let lastKey = ''
  let pendingKey = ''
  for (let i = 0; i < body.length; i++) {
    const c = body[i]
    if (inString) {
      if (c === '\\') { i++; continue }
      if (c === '"') {
        inString = false
        const top = stack[stack.length - 1]
        const s = body.slice(stringStart + 1, i)
        if (top?.obj && top.expectKey) pendingKey = s
      }
      continue
    }
    if (c === '"') { inString = true; stringStart = i; continue }
    if (c === '#') { const e = body.indexOf('\n', i); i = e < 0 ? body.length : e; continue }
    if (c === '/' && body[i + 1] === '/') { const e = body.indexOf('\n', i); i = e < 0 ? body.length : e; continue }
    if (c === '/' && body[i + 1] === '*') { const e = body.indexOf('*/', i + 2); i = e < 0 ? body.length : e + 1; continue }
    const top = stack[stack.length - 1]
    if (c === '{' || c === '[') {
      const key = top?.obj ? lastKey : top?.key || ''
      stack.push({ obj: c === '{', key, expectKey: c === '{' })
      continue
    }
    if (c === '}' || c === ']') { stack.pop(); continue }
    if (c === ':' && top?.obj) { top.expectKey = false; lastKey = pendingKey; continue }
    if (c === ',' && top?.obj) { top.expectKey = true; continue }
  }
  const top = stack[stack.length - 1]
  return {
    depth: stack.length, inString, stringStart, lastKey,
    expectKey: !!top?.obj && top.expectKey,
    parentKey: top?.key || '',
  }
}
