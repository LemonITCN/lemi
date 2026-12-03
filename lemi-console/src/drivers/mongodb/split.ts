// mongo shell 的语句切分：规则与服务端 lemi-service/internal/driver/mongodb/mshell/split.go 逐条一致
// （共用用例 mshell/testdata/split_cases.json，见 mongodb.test.ts）。偏移是 JS 字符串下标（UTF-16），
// 服务端按 UTF-8 字节处理；两边只对 ASCII 字符做判断，非 ASCII 字符一律当作标识符的一部分，所以切出来的语句相同。
//
//   - 顶层（不在括号、字符串、模板字符串、正则、注释里）的 ; 结束一条语句；
//   - 顶层换行结束一条语句，除非这一行最后一个有效字符是续行符号（. , ( [ { + - * / % = : ? & | ! < > ~ ^），
//     或下一个非空、非注释行以 . 开头（方法链换行）；
//   - // 与 /* */ 注释不单独成句；
//   - / 前一个有效记号是标识符、数字、字符串、) ] } 时是除号，否则是正则开始。
import { pickAt, type Statement } from '../registry'

const CONTINUES = '.,([{+-*/%=:?&|!<>~^'

/** 标识符或数字的字符（含 $ 与非 ASCII 字符）。 */
export function isWordChar(c: string): boolean {
  const code = c.charCodeAt(0)
  return c === '_' || c === '$' || (code >= 97 && code <= 122) || (code >= 65 && code <= 90) || (code >= 48 && code <= 57) || code >= 0x80
}

const isBlank = (c: string) => c === ' ' || c === '\t' || c === '\r' || c === '\f' || c === '\v'

/** 跳过以 text[i] 为引号的字符串；单、双引号不跨行（未闭合时停在行尾），模板字符串可以跨行。返回结束位置与经过的换行数。 */
export function skipQuoted(text: string, i: number): [number, number] {
  const q = text[i]
  const n = text.length
  let nl = 0
  i++
  while (i < n) {
    const c = text[i]
    if (c === '\\' && i + 1 < n) {
      if (text[i + 1] === '\n') nl++
      i += 2
      continue
    }
    if (c === q) return [i + 1, nl]
    if (c === '\n') {
      if (q !== '`') return [i, nl]
      nl++
    }
    i++
  }
  return [n, nl]
}

/** 跳过以 text[i] 为 / 的正则字面量（含字符组与标志），不跨行；不是完整的正则时返回 -1。 */
export function skipRegex(text: string, i: number): number {
  const n = text.length
  let j = i + 1
  if (j >= n || text[j] === '\n' || text[j] === '*' || text[j] === '/') return -1
  let inClass = false
  while (j < n) {
    const c = text[j]
    if (c === '\n') return -1
    if (c === '\\' && j + 1 < n) {
      if (text[j + 1] === '\n') return -1
      j += 2
      continue
    }
    if (c === '[') inClass = true
    else if (c === ']') inClass = false
    else if (c === '/' && !inClass) {
      j++
      while (j < n && isWordChar(text[j]) && text.charCodeAt(j) < 0x80) j++
      return j
    }
    j++
  }
  return -1
}

/** 下一个非空、非注释的字符是不是 .（方法链换行；.5 这样的数字不算）。i 在换行之后。 */
function nextStartsWithDot(text: string, i: number): boolean {
  const n = text.length
  while (i < n) {
    const c = text[i]
    if (isBlank(c) || c === '\n') { i++; continue }
    if (c === '/' && text[i + 1] === '/') {
      while (i < n && text[i] !== '\n') i++
      continue
    }
    if (c === '/' && text[i + 1] === '*') {
      const end = text.indexOf('*/', i + 2)
      if (end < 0) return false
      i = end + 2
      continue
    }
    if (c === '.') return !(i + 1 < n && text[i + 1] >= '0' && text[i + 1] <= '9')
    if (c === '?' && text[i + 1] === '.') return true
    return false
  }
  return false
}

function countNL(s: string): number {
  let k = 0
  for (let i = 0; i < s.length; i++) if (s[i] === '\n') k++
  return k
}

/** 把一段 shell 文本切成语句。 */
export function splitMongo(text: string): Statement[] {
  const out: Statement[] = []
  const n = text.length
  let i = 0
  let line = 1
  let depth = 0
  let start = -1
  let startLine = 0
  let lastEnd = -1
  let last = ''
  let prevValue = false
  const emit = (terminated: boolean) => {
    if (start >= 0 && lastEnd > start) out.push({ text: text.slice(start, lastEnd), startLine, start, end: lastEnd, terminated })
    start = -1
    lastEnd = -1
    last = ''
    depth = 0
    prevValue = false
  }
  const mark = (pos: number) => {
    if (start < 0) {
      start = pos
      startLine = line
    }
  }
  while (i < n) {
    const c = text[i]
    if (c === '\n') {
      line++
      i++
      if (depth === 0 && start >= 0 && !(last !== '' && CONTINUES.includes(last)) && !nextStartsWithDot(text, i)) emit(false)
    } else if (isBlank(c)) {
      i++
    } else if (c === '/' && text[i + 1] === '/') {
      while (i < n && text[i] !== '\n') i++
    } else if (c === '/' && text[i + 1] === '*') {
      const end = text.indexOf('*/', i + 2)
      if (end < 0) {
        line += countNL(text.slice(i))
        i = n
      } else {
        line += countNL(text.slice(i, end + 2))
        i = end + 2
      }
    } else if (c === "'" || c === '"' || c === '`') {
      mark(i)
      const [j, nl] = skipQuoted(text, i)
      line += nl
      i = j
      lastEnd = i
      last = c
      prevValue = true
    } else if (c === '/' && !prevValue) {
      mark(i)
      const j = skipRegex(text, i)
      if (j < 0) {
        i++
        lastEnd = i
        last = c
        prevValue = false
        continue
      }
      i = j
      lastEnd = i
      last = '/'
      prevValue = true
    } else if (c === ';' && depth === 0) {
      i++
      emit(true)
    } else {
      mark(i)
      if (c === '(' || c === '[' || c === '{') {
        depth++
        prevValue = false
      } else if (c === ')' || c === ']' || c === '}') {
        if (depth > 0) depth--
        prevValue = true
      } else {
        prevValue = isWordChar(c)
      }
      if (isWordChar(c)) {
        while (i < n && isWordChar(text[i])) i++
        lastEnd = i
        last = text[i - 1]
        continue
      }
      i++
      lastEnd = i
      last = c
    }
  }
  emit(false)
  return out
}

/** 光标所在的语句。 */
export function statementAt(text: string, cursor: number): Statement | undefined {
  return pickAt(splitMongo(text), text, cursor)
}
