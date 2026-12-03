// 保序的 JSON：解析成语法树（对象的字段顺序、数字的原文都不变），再按缩进打印。
// 整篇文档编辑要用：JSON.parse 会把 "2023" 这样像整数的字段名挪到最前面，按它回写的旧文档与库里的不一致，
// 乐观并发的整篇比较就会误报冲突。这里只认标准 JSON（Extended JSON 的 $oid、$date 等包装照常是对象）。

export type JNode =
  | { t: 'o'; e: [string, string, JNode][] } // [字段名原文（带引号）, 字段名, 值]
  | { t: 'a'; v: JNode[] }
  | { t: 's'; raw: string }
  | { t: 'n'; raw: string }
  | { t: 'l'; raw: 'true' | 'false' | 'null' }

export class JSONSyntaxError extends Error {
  pos: number
  line: number
  col: number
  constructor(msg: string, text: string, pos: number) {
    const before = text.slice(0, pos)
    const line = before.split('\n').length
    const col = pos - before.lastIndexOf('\n')
    super(msg)
    this.pos = pos
    this.line = line
    this.col = col
  }
}

const numRe = /-?(?:0|[1-9]\d*)(?:\.\d+)?(?:[eE][+-]?\d+)?/y
const strRe = /"(?:[^"\\\u0000-\u001f]|\\(?:["\\/bfnrt]|u[0-9a-fA-F]{4}))*"/y

/** 解析标准 JSON；出错时抛 JSONSyntaxError（带行列）。 */
export function parseOrdered(text: string): JNode {
  let i = 0
  const n = text.length
  const ws = () => { while (i < n && (text[i] === ' ' || text[i] === '\t' || text[i] === '\n' || text[i] === '\r')) i++ }
  const fail = (msg: string): never => { throw new JSONSyntaxError(msg, text, i) }
  const str = (): string => {
    strRe.lastIndex = i
    const m = strRe.exec(text)
    if (!m) fail('字符串不合法')
    i += m![0].length
    return m![0]
  }
  const value = (depth: number): JNode => {
    if (depth > 200) fail('嵌套太深')
    ws()
    const c = text[i]
    if (c === '{') {
      i++
      const e: [string, string, JNode][] = []
      ws()
      if (text[i] === '}') { i++; return { t: 'o', e } }
      for (;;) {
        ws()
        if (text[i] !== '"') fail('这里应是用双引号括起来的字段名')
        const raw = str()
        ws()
        if (text[i] !== ':') fail('字段名后面应是冒号')
        i++
        e.push([raw, JSON.parse(raw), value(depth + 1)])
        ws()
        if (text[i] === ',') { i++; continue }
        if (text[i] === '}') { i++; return { t: 'o', e } }
        fail('这里应是逗号或 }')
      }
    }
    if (c === '[') {
      i++
      const v: JNode[] = []
      ws()
      if (text[i] === ']') { i++; return { t: 'a', v } }
      for (;;) {
        v.push(value(depth + 1))
        ws()
        if (text[i] === ',') { i++; continue }
        if (text[i] === ']') { i++; return { t: 'a', v } }
        fail('这里应是逗号或 ]')
      }
    }
    if (c === '"') return { t: 's', raw: str() }
    for (const lit of ['true', 'false', 'null'] as const) {
      if (text.startsWith(lit, i)) { i += lit.length; return { t: 'l', raw: lit } }
    }
    numRe.lastIndex = i
    const m = numRe.exec(text)
    if (m && m[0].length) {
      i += m[0].length
      return { t: 'n', raw: m[0] }
    }
    return fail(i >= n ? '内容不完整' : '这里应是 JSON 值')
  }
  const v = value(0)
  ws()
  if (i < n) fail('值后面还有多余的内容')
  return v
}

/** 打印：indent 为空串时紧凑（与 JSON.stringify 无空格的写法相同）。 */
export function printOrdered(node: JNode, indent = '  ', level = 0): string {
  const pad = (k: number) => (indent ? '\n' + indent.repeat(k) : '')
  const sep = indent ? ': ' : ':'
  switch (node.t) {
    case 'o':
      if (!node.e.length) return '{}'
      return '{' + node.e.map(([raw, , v]) => pad(level + 1) + raw + sep + printOrdered(v, indent, level + 1)).join(',') + pad(level) + '}'
    case 'a':
      if (!node.v.length) return '[]'
      // 短的标量数组写在一行
      if (indent && node.v.every((x) => x.t !== 'o' && x.t !== 'a')) {
        const flat = '[' + node.v.map((x) => printOrdered(x, '', 0)).join(', ') + ']'
        if (flat.length <= 60) return flat
      }
      return '[' + node.v.map((v) => pad(level + 1) + printOrdered(v, indent, level + 1)).join(',') + pad(level) + ']'
    default:
      return node.raw
  }
}

/** 顶层字段（对象时）；不是对象返回 undefined。 */
export function topField(node: JNode, name: string): JNode | undefined {
  if (node.t !== 'o') return undefined
  return node.e.find(([, k]) => k === name)?.[2]
}
