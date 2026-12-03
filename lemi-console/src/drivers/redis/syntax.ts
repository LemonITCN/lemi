// Redis 命令文本的切分与参数解析（docs/drivers/redis.md §6.1、§6.2），与服务端 internal/driver/redis 一致，
// 两边共用 lemi-service/internal/driver/redis/testdata/split_cases.json。偏移是 JS 字符串下标（UTF-16）。
//
// 切分：一行一条命令；语句开头的 # 是注释；引号内的换行不切断（双引号里 \ 转义下一个字符，单引号里只有 \' 是转义）；
// 引号外行尾的 \ 是续行。参数：与 redis-cli 的 sdssplitargs 相同（\xHH、\n、\r、\t、\b、\a，闭合引号后必须是空白）。
import type { Statement } from '../registry'

const isLineSpace = (c: string) => c === ' ' || c === '\t' || c === '\r'
/** C 的 isspace（sdssplitargs 用它判断参数边界） */
const isSpace = (c: string) => c === ' ' || c === '\t' || c === '\n' || c === '\r' || c === '\v' || c === '\f'
const isHex = (c: string | undefined) => !!c && /^[0-9a-fA-F]$/.test(c)

/** 引号外的续行：反斜杠后紧跟 \n 或 \r\n，返回续行占的长度（不是续行返回 0）。 */
function continuation(s: string, i: number): number {
  if (s[i] !== '\\') return 0
  if (s[i + 1] === '\n') return 2
  if (s[i + 1] === '\r' && s[i + 2] === '\n') return 3
  return 0
}

/** 把文本切成命令（Statement 的约定见 drivers/registry.ts）。 */
export function splitRedis(text: string): Statement[] {
  const out: Statement[] = []
  const n = text.length
  let i = 0
  let line = 1
  while (i < n) {
    // 跳过行首空白与空行
    while (i < n) {
      const c = text[i]
      if (isLineSpace(c)) i++
      else if (c === '\n') { i++; line++ }
      else break
    }
    if (i >= n) break
    if (text[i] === '#') {
      while (i < n && text[i] !== '\n') i++
      continue
    }
    const start = i
    const startLine = line
    let quote = ''
    while (i < n) {
      const c = text[i]
      if (quote === '"') {
        if (c === '\\' && i + 1 < n) {
          if (text[i + 1] === '\n') line++
          i += 2
          continue
        }
        if (c === '"') quote = ''
        else if (c === '\n') line++
        i++
        continue
      }
      if (quote === "'") {
        if (c === '\\' && text[i + 1] === "'") { i += 2; continue }
        if (c === "'") quote = ''
        else if (c === '\n') line++
        i++
        continue
      }
      if (c === '"' || c === "'") { quote = c; i++; continue }
      const cont = continuation(text, i)
      if (cont) { i += cont; line++; continue }
      if (c === '\n') break
      i++
    }
    let end = i
    while (end > start && isSpace(text[end - 1])) end--
    if (end > start) out.push({ text: text.slice(start, end), startLine, start, end, terminated: i < n })
  }
  return out
}

/** 一个参数：value 为解析后的值（\xHH 得到对应码位的字符），start / end 为在语句里的位置。 */
export interface Token { value: string; start: number; end: number; quoted: boolean }

export interface ParsedArgs {
  tokens: Token[]
  /** 解析错误（引号不配对、闭合引号后不是空白）：位置与原因；有错误时 tokens 为出错前已完整的参数，partial 为正在解析的参数 */
  error?: { pos: number; reason: 'unterminated' | 'after_quote' }
  partial?: Token
}

/** 按 sdssplitargs 的规则解析一条命令的参数（续行的 \ + 换行视为空白）。 */
export function parseArgs(s: string): ParsedArgs {
  const tokens: Token[] = []
  const n = s.length
  let i = 0
  for (;;) {
    // 参数之间的空白（含续行）
    for (;;) {
      if (i < n && isSpace(s[i])) { i++; continue }
      const cont = continuation(s, i)
      if (cont) { i += cont; continue }
      break
    }
    if (i >= n) return { tokens }
    const start = i
    let cur = ''
    let quoted = false
    let inq = false
    let insq = false
    for (;;) {
      if (inq) {
        if (i >= n) return { tokens, error: { pos: start, reason: 'unterminated' }, partial: { value: cur, start, end: i, quoted: true } }
        const c = s[i]
        if (c === '\\' && s[i + 1] === 'x' && isHex(s[i + 2]) && isHex(s[i + 3])) {
          cur += String.fromCharCode(parseInt(s.slice(i + 2, i + 4), 16))
          i += 4
        } else if (c === '\\' && i + 1 < n) {
          const e = s[i + 1]
          cur += e === 'n' ? '\n' : e === 'r' ? '\r' : e === 't' ? '\t' : e === 'b' ? '\b' : e === 'a' ? '\x07' : e
          i += 2
        } else if (c === '"') {
          i++
          if (i < n && !isSpace(s[i]) && !continuation(s, i)) return { tokens, error: { pos: i, reason: 'after_quote' }, partial: { value: cur, start, end: i, quoted: true } }
          inq = false
          break
        } else {
          cur += c
          i++
        }
        continue
      }
      if (insq) {
        if (i >= n) return { tokens, error: { pos: start, reason: 'unterminated' }, partial: { value: cur, start, end: i, quoted: true } }
        const c = s[i]
        if (c === '\\' && s[i + 1] === "'") {
          cur += "'"
          i += 2
        } else if (c === "'") {
          i++
          if (i < n && !isSpace(s[i]) && !continuation(s, i)) return { tokens, error: { pos: i, reason: 'after_quote' }, partial: { value: cur, start, end: i, quoted: true } }
          insq = false
          break
        } else {
          cur += c
          i++
        }
        continue
      }
      if (i >= n || isSpace(s[i]) || continuation(s, i)) break
      const c = s[i]
      if (c === '"') { inq = true; quoted = true; i++ }
      else if (c === "'") { insq = true; quoted = true; i++ }
      else { cur += c; i++ }
    }
    tokens.push({ value: cur, start, end: i, quoted })
  }
}

/** 光标所在的语句（光标在语句里或紧跟其后的同一行）；不在任何语句里时返回空。参数提示与补全用。 */
export function statementAround(text: string, pos: number): Statement | undefined {
  for (const st of splitRedis(text)) {
    if (pos < st.start) return undefined
    if (pos <= st.end) return st
    // 语句结束后同一行的空白里
    const between = text.slice(st.end, pos)
    if (!between.includes('\n') && !between.trim()) return st
  }
  return undefined
}

/** 光标在第几个参数（0 = 命令名）以及当前参数已输入的部分。 */
export function argAt(stmt: string, offset: number): { index: number; prefix: string; tokens: Token[]; inToken?: Token } {
  const p = parseArgs(stmt.slice(0, offset))
  const toks = p.partial ? [...p.tokens, p.partial] : p.tokens
  const last = toks[toks.length - 1]
  if (last && last.end === offset) return { index: toks.length - 1, prefix: last.value, tokens: toks, inToken: last }
  return { index: toks.length, prefix: '', tokens: toks }
}

// ---------- 引号（§5、§6.2） ----------

/** 参数是否需要加引号才能在控制台里原样表示。 */
export function needsQuote(s: string): boolean {
  if (s === '') return true
  for (let i = 0; i < s.length; i++) {
    const c = s.charCodeAt(i)
    if (c <= 0x20 || c === 0x7f || c === 0x22 || c === 0x27 || c === 0x5c) return true
  }
  return false
}

/** 写成 redis-cli 的双引号字符串（只转义必要的字符，中文等原样保留）。 */
export function quoteRedis(s: string): string {
  let out = '"'
  for (let i = 0; i < s.length; i++) {
    const ch = s[i]
    const c = s.charCodeAt(i)
    if (ch === '\\') out += '\\\\'
    else if (ch === '"') out += '\\"'
    else if (ch === '\n') out += '\\n'
    else if (ch === '\r') out += '\\r'
    else if (ch === '\t') out += '\\t'
    else if (c === 7) out += '\\a'
    else if (c === 8) out += '\\b'
    else if (c < 0x20 || c === 0x7f) out += '\\x' + c.toString(16).padStart(2, '0')
    else out += ch
  }
  return out + '"'
}

/** 一个参数在控制台里的写法：需要时加引号。 */
export function quoteArg(s: string): string { return needsQuote(s) ? quoteRedis(s) : s }

/**
 * 接口里的键名（§5 的编码：原样，或以 " 开头的转义形式）写成控制台参数：转义形式本身就是合法的双引号参数，原样使用；
 * 其他按需要加引号（例如含空格的键）。
 */
export function keyArg(encoded: string): string {
  if (encoded.length >= 2 && encoded.startsWith('"') && encoded.endsWith('"')) {
    const p = parseArgs(encoded)
    if (!p.error && p.tokens.length === 1 && p.tokens[0].end === encoded.length) return encoded
  }
  return quoteArg(encoded)
}

/** 键名里的 glob 特殊字符转义（文件夹前缀 → 键模式）。 */
export function globEscape(s: string): string { return s.replace(/[*?[\]\\]/g, (m) => '\\' + m) }
