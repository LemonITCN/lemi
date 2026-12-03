// mongo shell 的格式化：按 split.ts 切出语句，逐条分词后重排空白——放得下一行（80 列）的对象 / 数组写成一行，
// 放不下的逐项换行缩进两格；很长的方法链在 .sort( 等处换行。只改空白，不改任何记号（测试逐条比对记号序列），
// 换行只出现在括号里面或方法链的点号之前，不会改变语句的切分。语句里有注释、或是 use / show 这类按行解析的命令时原样保留，
// 语句之间的分隔、空行与注释也原样保留。
import { isWordChar, skipQuoted, skipRegex, splitMongo } from './split'

export interface Tok { t: 'str' | 'regex' | 'num' | 'word' | 'op' | 'comment'; s: string }

const OPS3 = ['===', '!==', '>>>', '...', '**=']
const OPS2 = ['==', '!=', '<=', '>=', '&&', '||', '??', '?.', '=>', '++', '--', '**', '+=', '-=', '*=', '/=', '%=', '<<', '>>']

/** 分词（不含空白）；遇到没闭合的字符串等返回 null。 */
export function tokenize(text: string): Tok[] | null {
  const out: Tok[] = []
  const n = text.length
  let i = 0
  let prevValue = false
  while (i < n) {
    const c = text[i]
    if (c === ' ' || c === '\t' || c === '\r' || c === '\n' || c === '\f' || c === '\v') { i++; continue }
    if (c === '/' && text[i + 1] === '/') {
      const e = text.indexOf('\n', i)
      const end = e < 0 ? n : e
      out.push({ t: 'comment', s: text.slice(i, end) })
      i = end
      continue
    }
    if (c === '/' && text[i + 1] === '*') {
      const e = text.indexOf('*/', i + 2)
      if (e < 0) return null
      out.push({ t: 'comment', s: text.slice(i, e + 2) })
      i = e + 2
      continue
    }
    if (c === '"' || c === "'" || c === '`') {
      const [j] = skipQuoted(text, i)
      if (j > n || text[j - 1] !== c || j === i + 1) return null
      out.push({ t: 'str', s: text.slice(i, j) })
      i = j
      prevValue = true
      continue
    }
    if (c === '/' && !prevValue) {
      const j = skipRegex(text, i)
      if (j < 0) return null
      out.push({ t: 'regex', s: text.slice(i, j) })
      i = j
      prevValue = true
      continue
    }
    if (isWordChar(c) || (c === '.' && /[0-9]/.test(text[i + 1] || ''))) {
      let j = i + 1
      if (/[0-9.]/.test(c)) {
        // 数字：含小数点与指数（1e-5）
        while (j < n && (isWordChar(text[j]) || text[j] === '.' || ((text[j] === '-' || text[j] === '+') && /[eE]/.test(text[j - 1]) && !/^0[xX]/.test(text.slice(i, j))))) j++
        out.push({ t: 'num', s: text.slice(i, j) })
      } else {
        while (j < n && isWordChar(text[j])) j++
        out.push({ t: 'word', s: text.slice(i, j) })
      }
      i = j
      prevValue = true
      continue
    }
    const three = text.slice(i, i + 3)
    const two = text.slice(i, i + 2)
    const op = OPS3.includes(three) ? three : OPS2.includes(two) && !(two === '?.' && /[0-9]/.test(text[i + 2] || '')) ? two : c
    out.push({ t: 'op', s: op })
    i += op.length
    prevValue = op === ')' || op === ']' || op === '}'
  }
  return out
}

type Node = { k: 't'; tok: Tok } | Group
interface Group { k: 'g'; open: string; close: string; parts: Node[][]; trailing: boolean }

const CLOSE: Record<string, string> = { '(': ')', '[': ']', '{': '}' }

/** 记号 → 树（括号成组，组内按逗号分段）；括号不配对时返回 null。 */
function build(toks: Tok[]): Node[] | null {
  let i = 0
  const seq = (close: string | null): { parts: Node[][]; trailing: boolean } | null => {
    const parts: Node[][] = [[]]
    while (i < toks.length) {
      const tk = toks[i]
      if (tk.t === 'op' && (tk.s === ')' || tk.s === ']' || tk.s === '}')) {
        if (tk.s !== close) return null
        i++
        const trailing = parts.length > 1 && parts[parts.length - 1].length === 0
        if (trailing) parts.pop()
        return { parts, trailing }
      }
      if (tk.t === 'op' && CLOSE[tk.s]) {
        i++
        const inner = seq(CLOSE[tk.s])
        if (!inner) return null
        parts[parts.length - 1].push({ k: 'g', open: tk.s, close: CLOSE[tk.s], parts: inner.parts, trailing: inner.trailing })
        continue
      }
      if (close && tk.t === 'op' && tk.s === ',') {
        // 中间的空段（[1, , 2] 这样的空位）不格式化
        if (!parts[parts.length - 1].length) return null
        parts.push([])
        i++
        continue
      }
      parts[parts.length - 1].push({ k: 't', tok: tk })
      i++
    }
    return close ? null : { parts, trailing: false }
  }
  const top = seq(null)
  return top ? top.parts[0] : null
}

const UNARY = new Set(['!', '~', '-', '+', '...', '++', '--'])

const isOp = (n: Node | undefined, ...ops: string[]): boolean => !!n && n.k === 't' && n.tok.t === 'op' && (!ops.length || ops.includes(n.tok.s))

/** 元素是不是一个值的结尾（标识符、数字、字符串、正则、括号组）。 */
const endsValue = (n: Node | undefined): boolean => !!n && (n.k === 'g' || n.tok.t !== 'op')

/** 两个相邻元素之间要不要空格。prev2 是 prev 前面的元素（判断一元运算符）。 */
function space(prev2: Node | undefined, prev: Node, next: Node): boolean {
  if (isOp(next, ',', ';', ':', '.', '?.')) return false
  if (isOp(prev, '.', '?.')) return false
  if (isOp(prev, ',', ':', ';')) return true
  // 调用与下标：紧跟在值后面
  if (next.k === 'g' && (next.open === '(' || next.open === '[') && endsValue(prev)) return false
  // 一元运算符（前面没有值）：后面不加空格
  if (prev.k === 't' && prev.tok.t === 'op' && UNARY.has(prev.tok.s) && !endsValue(prev2)) return false
  return true
}

const WIDTH = 80

function hasComment(nodes: Node[]): boolean {
  return nodes.some((n) => (n.k === 't' ? n.tok.t === 'comment' : n.parts.some(hasComment)))
}

function flatSeq(seq: Node[]): string {
  let s = ''
  seq.forEach((n, i) => {
    if (i > 0 && space(seq[i - 2], seq[i - 1], n)) s += ' '
    s += n.k === 't' ? n.tok.s : flatGroup(n)
  })
  return s
}

/** 一行写完的组（末尾多余的逗号去掉，不影响含义）。 */
function flatGroup(g: Group): string {
  const parts = g.parts.filter((p) => p.length)
  if (!parts.length) return g.open + g.close
  const inner = parts.map(flatSeq).join(', ')
  return g.open === '{' ? `{ ${inner} }` : g.open + inner + g.close
}

const ind = (n: number) => '  '.repeat(n)

/** 按列宽排一个序列；col 为当前行已占的列数。返回文本。 */
function printSeq(seq: Node[], level: number, col: number): string {
  let s = ''
  let c = col
  seq.forEach((n, i) => {
    if (i > 0 && space(seq[i - 2], seq[i - 1], n)) { s += ' '; c++ }
    const piece = n.k === 't' ? n.tok.s : printGroup(n, level, c)
    s += piece
    const nl = piece.lastIndexOf('\n')
    c = nl >= 0 ? piece.length - nl - 1 : c + piece.length
  })
  return s
}

function printGroup(g: Group, level: number, col: number): string {
  const flat = flatGroup(g)
  if (col + flat.length <= WIDTH && !flat.includes('\n')) return flat
  const parts = g.parts.filter((p) => p.length)
  if (!parts.length) return g.open + g.close
  if (g.open === '(') {
    // 参数不单独换行：逐个排（里面的对象放不下时自己换行）
    let s = '('
    let c = col + 1
    parts.forEach((p, i) => {
      if (i > 0) { s += ', '; c += 2 }
      const piece = printSeq(p, level, c)
      s += piece
      const nl = piece.lastIndexOf('\n')
      c = nl >= 0 ? piece.length - nl - 1 : c + piece.length
    })
    return s + ')'
  }
  const lines = parts.map((p) => ind(level + 1) + printSeq(p, level + 1, (level + 1) * 2))
  return g.open + '\n' + lines.join(',\n') + '\n' + ind(level) + g.close
}

/** 顶层：很长时在方法链的点号前换行（.sort( 等，第一个调用之后）。 */
function printTop(seq: Node[]): string {
  const flat = flatSeq(seq)
  if (flat.length <= WIDTH && !flat.includes('\n')) return flat
  // 找出「前一个元素是调用的括号组、后面是 方法名(…)」的点号
  const breaks = new Set<number>()
  for (let i = 1; i + 2 < seq.length; i++) {
    const p = seq[i - 1]
    const d = seq[i]
    const w = seq[i + 1]
    const g = seq[i + 2]
    if (p.k === 'g' && p.open === '(' && d.k === 't' && d.tok.s === '.' && w.k === 't' && w.tok.t === 'word' && g.k === 'g' && g.open === '(') breaks.add(i)
  }
  if (!breaks.size) return printSeq(seq, 0, 0)
  let s = ''
  let start = 0
  const segs: Node[][] = []
  for (const b of [...breaks].sort((a, z) => a - z)) {
    segs.push(seq.slice(start, b))
    start = b
  }
  segs.push(seq.slice(start))
  segs.forEach((seg, i) => {
    if (i === 0) s += printSeq(seg, 0, 0)
    else s += '\n' + ind(1) + printSeq(seg, 1, 2)
  })
  return s
}

/** 格式化一条语句；不能格式化（有注释、按行解析的命令、括号不配对）时原样返回。 */
export function formatStatement(text: string): string {
  if (/^\s*(use|show)\b/.test(text) && !/^\s*(use|show)\s*[.([]/.test(text)) return text
  const toks = tokenize(text)
  if (!toks || toks.some((x) => x.t === 'comment')) return text
  const tree = build(toks)
  if (!tree || hasComment(tree)) return text
  return printTop(tree)
}

/** 格式化整段文本：逐条语句格式化，语句之间的原文（分号、空行、注释）不动。 */
export function formatMongo(text: string): string {
  const stmts = splitMongo(text)
  let out = ''
  let pos = 0
  for (const st of stmts) {
    out += text.slice(pos, st.start) + formatStatement(st.text)
    pos = st.end
  }
  return out + text.slice(pos)
}
