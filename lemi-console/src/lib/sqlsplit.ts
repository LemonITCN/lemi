// SQL 语句切分（控制台找光标所在语句、执行选中或全部用）。规则与后端 lemi-service/internal/sqlsplit 完全一致，
// 两边共用 lemi-service/internal/sqlsplit/testdata/cases.json 里的用例。偏移是 JS 字符串下标（UTF-16），src.slice(start, end) === text。
// PostgreSQL 的规则见 splitPostgres（对应后端 sqlsplit/postgres.go）。
export type Dialect = 'mysql' | 'sqlite' | 'postgres'

export interface Statement {
  text: string
  startLine: number
  start: number
  end: number
  terminated: boolean
}

const ST = { invalid: 0, start: 1, normal: 2, explain: 3, create: 4, trigger: 5, semi: 6, end: 7 }
const TK = { semi: 0, ws: 1, other: 2, explain: 3, create: 4, temp: 5, trigger: 6, end: 7 }
const trans = [
  [ST.start, ST.invalid, ST.normal, ST.explain, ST.create, ST.normal, ST.normal, ST.normal],
  [ST.start, ST.start, ST.normal, ST.explain, ST.create, ST.normal, ST.normal, ST.normal],
  [ST.start, ST.normal, ST.normal, ST.normal, ST.normal, ST.normal, ST.normal, ST.normal],
  [ST.start, ST.explain, ST.explain, ST.normal, ST.create, ST.normal, ST.normal, ST.normal],
  [ST.start, ST.create, ST.normal, ST.normal, ST.normal, ST.create, ST.trigger, ST.normal],
  [ST.semi, ST.trigger, ST.trigger, ST.trigger, ST.trigger, ST.trigger, ST.trigger, ST.trigger],
  [ST.semi, ST.semi, ST.trigger, ST.trigger, ST.trigger, ST.trigger, ST.trigger, ST.end],
  [ST.start, ST.end, ST.trigger, ST.trigger, ST.trigger, ST.trigger, ST.trigger, ST.trigger],
]

const isSpace = (c: string) => c === ' ' || c === '\t' || c === '\n' || c === '\r' || c === '\f' || c === '\v'
const isIdent = (c: string) => /[A-Za-z0-9_$]/.test(c) || c.charCodeAt(0) >= 0x80

export function splitSQL(src: string, dialect: Dialect, opts: { noBackslashEscapes?: boolean } = {}): Statement[] {
  if (dialect === 'postgres') return splitPostgres(src)
  const mysql = dialect !== 'sqlite'
  const out: Statement[] = []
  let pos = 0
  let line = 1
  let delim = ';'
  let inCond = false
  let trig = ST.invalid
  let stmtStart = -1
  let stmtLine = 0
  let lastSig = 0
  const n = src.length
  const feed = (tk: number) => { if (!mysql) trig = trans[trig][tk] }
  const mark = () => { if (stmtStart < 0) { stmtStart = pos; stmtLine = line } }
  const sig = () => { lastSig = pos }
  const emit = (terminated: boolean) => {
    out.push({ text: src.slice(stmtStart, lastSig), startLine: stmtLine, start: stmtStart, end: lastSig, terminated })
    stmtStart = -1
  }
  const skipLine = () => { while (pos < n && src[pos] !== '\n') pos++ }
  const skipBlock = () => {
    pos += 2
    while (pos < n) {
      if (src[pos] === '*' && src[pos + 1] === '/') { pos += 2; return }
      if (src[pos] === '\n') line++
      pos++
    }
  }
  const scanQuoted = (q: string, backslash: boolean) => {
    pos++
    while (pos < n) {
      const c = src[pos]
      if (backslash && c === '\\') {
        pos++
        if (pos < n) { if (src[pos] === '\n') line++; pos++ }
        continue
      }
      if (c === q) {
        pos++
        if (src[pos] === q) { pos++; continue }
        return
      }
      if (c === '\n') line++
      pos++
    }
  }
  const scanUntil = (end: string) => {
    pos++
    while (pos < n) {
      const c = src[pos++]
      if (c === '\n') line++
      if (c === end) return
    }
  }
  const scanWord = (): number => {
    const s0 = pos
    while (pos < n && isIdent(src[pos])) pos++
    const w = src.slice(s0, pos).toLowerCase()
    switch (w) {
      case 'create': return TK.create
      case 'temp': case 'temporary': return TK.temp
      case 'trigger': return TK.trigger
      case 'explain': return TK.explain
      case 'end': return TK.end
    }
    return TK.other
  }
  const delimiterDirective = (): boolean => {
    const kw = 'delimiter'
    if (src.slice(pos, pos + kw.length).toLowerCase() !== kw) return false
    const sep = src[pos + kw.length]
    if (sep !== ' ' && sep !== '\t') return false
    let end = kw.length
    while (pos + end < n && end < 4096 && src[pos + end] !== '\n' && src[pos + end] !== '\r') end++
    const rest = src.slice(pos + kw.length, pos + end).replace(/^[ \t]+/, '')
    let arg = ''
    if (rest) {
      const q = rest[0]
      if (q === "'" || q === '"' || q === '`') {
        const j = rest.indexOf(q, 1)
        if (j >= 0) arg = rest.slice(1, j)
      } else {
        const m = rest.search(/[ \t]/)
        arg = m < 0 ? rest : rest.slice(0, m)
      }
    }
    if (!arg || arg.includes('\\')) return false
    delim = arg
    pos += end
    return true
  }

  while (true) {
    if (pos >= n) {
      if (stmtStart >= 0) emit(false)
      return out
    }
    const c = src[pos]
    if (pos === 0 && c === '﻿') { pos++; continue }
    if (isSpace(c)) {
      if (c === '\n') line++
      pos++
      feed(TK.ws)
      continue
    }
    if (inCond) {
      if (c === '*' && src[pos + 1] === '/') {
        mark()
        pos += 2
        inCond = false
        sig()
        continue
      }
    } else if (mysql) {
      if (src.startsWith(delim, pos)) {
        pos += delim.length
        if (stmtStart >= 0) emit(true)
        continue
      }
      if (stmtStart < 0 && (c === 'd' || c === 'D') && delimiterDirective()) continue
    } else if (c === ';') {
      feed(TK.semi)
      if (trig === ST.start) {
        pos++
        if (stmtStart >= 0) emit(true)
        continue
      }
      mark()
      pos++
      sig()
      continue
    }
    if (c === '#' && mysql) { skipLine(); feed(TK.ws); continue }
    if (c === '-' && src[pos + 1] === '-') {
      const n2 = src[pos + 2]
      if (!mysql || n2 === undefined || n2.charCodeAt(0) <= 32 || n2.charCodeAt(0) === 0x7f) { skipLine(); feed(TK.ws); continue }
    }
    if (c === '/' && src[pos + 1] === '*') {
      if (mysql && !inCond) {
        const n2 = src[pos + 2]
        const n3 = src[pos + 3]
        if (n2 === '!' || (n2 === 'M' && n3 === '!')) {
          mark()
          pos += n2 === '!' ? 3 : 4
          inCond = true
          sig()
          continue
        }
      }
      skipBlock()
      feed(TK.ws)
      continue
    }
    mark()
    if (c === "'" || c === '"') { scanQuoted(c, mysql && !opts.noBackslashEscapes); feed(TK.other) }
    else if (c === '`') { scanQuoted(c, false); feed(TK.other) }
    else if (c === '[' && !mysql) { scanUntil(']'); feed(TK.other) }
    else if (!mysql && isIdent(c)) feed(scanWord())
    else { pos++; feed(TK.other) }
    sig()
  }
}

/** 光标所在（或紧挨着的）语句。 */
export function statementAt(src: string, dialect: Dialect, cursor: number): Statement | undefined {
  const list = splitSQL(src, dialect)
  if (!list.length) return undefined
  // 光标在语句内或语句后的分隔符与空白里，都算这一条
  let best: Statement | undefined
  for (const s of list) {
    if (cursor >= s.start) best = s
    else break
  }
  if (!best) return list[0]
  const next = list[list.indexOf(best) + 1]
  if (next && cursor > best.end) {
    // 光标在两条语句之间：如果和上一条之间只有分隔符/空白且在同一行，取上一条，否则取下一条
    const between = src.slice(best.end, cursor)
    if (between.includes('\n') && src.slice(cursor, next.start).trim() === '') return next
  }
  return best
}

const isDollarTagStart = (c: string) => /[A-Za-z_]/.test(c) || c.charCodeAt(0) >= 0x80
const isDollarTagCont = (c: string) => isDollarTagStart(c) || (c >= '0' && c <= '9')
const PG_TRACKED = ['create', 'function', 'procedure', 'or', 'replace']

/**
 * PostgreSQL 切分（与 psql 一致，见后端 sqlsplit/postgres.go）：单引号字符串只认双写，E'…' 另认反斜杠转义；
 * 双引号标识符；美元引号 $tag$…$tag$；-- 行注释；可嵌套的块注释；括号里的分号不切断；
 * CREATE [OR REPLACE] FUNCTION|PROCEDURE 括号外的 BEGIN … END（含其中的 CASE … END）里的分号不切断；
 * 语句开头的反斜杠到行尾是一条 psql 元命令（单独一条语句）。
 */
export function splitPostgres(src: string): Statement[] {
  const out: Statement[] = []
  const n = src.length
  let pos = 0
  let line = 1
  let stmtStart = -1
  let stmtLine = 0
  let lastSig = 0
  let paren = 0
  let begin = 0
  let words = 0
  let idents = ['', '', '', '']
  const reset = () => { paren = 0; begin = 0; words = 0; idents = ['', '', '', ''] }
  const mark = () => { if (stmtStart < 0) { stmtStart = pos; stmtLine = line } }
  const sig = () => { lastSig = pos }
  const emit = (terminated: boolean) => {
    out.push({ text: src.slice(stmtStart, lastSig), startLine: stmtLine, start: stmtStart, end: lastSig, terminated })
    stmtStart = -1
  }
  const word = (w: string) => {
    if (words < 4 && PG_TRACKED.includes(w)) idents[words] = w[0]
    words++
    const id = idents
    if (id[0] === 'c' && (id[1] === 'f' || id[1] === 'p' || (id[1] === 'o' && id[2] === 'r' && (id[3] === 'f' || id[3] === 'p'))) && paren === 0) {
      if (w === 'begin') begin++
      else if (w === 'case') { if (begin >= 1) begin++ }
      else if (w === 'end') { if (begin > 0) begin-- }
    }
  }
  const scanQuoted = (q: string, backslash: boolean) => {
    pos++
    while (pos < n) {
      const c = src[pos]
      if (backslash && c === '\\') {
        pos++
        if (pos < n) { if (src[pos] === '\n') line++; pos++ }
        continue
      }
      if (c === q) {
        pos++
        if (src[pos] === q) { pos++; continue }
        return
      }
      if (c === '\n') line++
      pos++
    }
  }
  const skipNested = () => {
    pos += 2
    let depth = 1
    while (pos < n) {
      const c = src[pos]
      if (c === '\n') { line++; pos++; continue }
      if (c === '*' && src[pos + 1] === '/') { pos += 2; if (--depth === 0) return; continue }
      if (c === '/' && src[pos + 1] === '*') { pos += 2; depth++; continue }
      pos++
    }
  }
  const scanDollar = () => {
    const nx = src[pos + 1]
    if (nx === undefined) { pos++; return }
    if (nx >= '0' && nx <= '9') {
      pos++
      while (pos < n && src[pos] >= '0' && src[pos] <= '9') pos++
      return
    }
    let tagLen = 0
    if (nx !== '$') {
      if (!isDollarTagStart(nx)) { pos++; return }
      let i = 1
      for (;;) {
        const c = src[pos + i]
        if (c === undefined) { pos++; return }
        if (c === '$') break
        if (!isDollarTagCont(c)) { pos++; return }
        i++
      }
      tagLen = i - 1
    }
    const tag = src.slice(pos, pos + tagLen + 2)
    pos += tag.length
    while (pos < n) {
      const c = src[pos]
      if (c === '\n') { line++; pos++; continue }
      if (c === '$' && src.startsWith(tag, pos)) { pos += tag.length; return }
      pos++
    }
  }
  while (true) {
    if (pos >= n) {
      if (stmtStart >= 0) { reset(); emit(false) }
      return out
    }
    const c = src[pos]
    if (pos === 0 && c === '﻿') { pos++; continue }
    if (isSpace(c)) { if (c === '\n') line++; pos++; continue }
    if (c === ';' && paren === 0 && begin === 0) {
      pos++
      reset()
      if (stmtStart >= 0) emit(true)
      continue
    }
    if (c === '-' && src[pos + 1] === '-') { while (pos < n && src[pos] !== '\n') pos++; continue }
    if (c === '/' && src[pos + 1] === '*') { skipNested(); continue }
    if (c === '\\' && stmtStart < 0) {
      mark()
      while (pos < n && src[pos] !== '\n') { const ch = src[pos++]; if (!isSpace(ch)) sig() }
      reset()
      emit(true)
      continue
    }
    mark()
    if (c === "'") scanQuoted("'", false)
    else if (c === '"') scanQuoted('"', false)
    else if (c === '$') scanDollar()
    else if (c === '(') { paren++; pos++ }
    else if (c === ')') { if (paren > 0) paren--; pos++ }
    else if (c >= '0' && c <= '9') { while (pos < n && (isIdent(src[pos]) || src[pos] === '.')) pos++ }
    else if (isIdent(c)) {
      const s0 = pos
      while (pos < n && isIdent(src[pos])) pos++
      // 与后端一致：只看不超过 10 个字符的词（要跟踪的关键字都是短 ASCII 词）
      const w = pos - s0 <= 10 ? src.slice(s0, pos).toLowerCase() : ''
      word(w)
      if (w === 'e' && src[pos] === "'") scanQuoted("'", true)
    } else pos++
    sig()
  }
}
