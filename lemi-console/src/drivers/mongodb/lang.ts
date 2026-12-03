// mongo shell 的编辑器语言：JavaScript 风格的高亮（流式分词，规则同 split.ts：/ 前是值时为除号，否则为正则）
// 与补全（db.<集合>、集合方法、游标方法、库方法、rs / sh、$ 操作符、按结构快照补字段名与 "$字段" 引用、构造器）。
import { StreamLanguage, type StringStream } from '@codemirror/language'
import type { Completion, CompletionContext, CompletionResult, CompletionSource } from '@codemirror/autocomplete'
import type { Extension } from '@codemirror/state'
import { tags as t } from '@lezer/highlight'

// ---------- 词表（与服务端 mshell/classify.go 的方法清单一致；禁止的方法不列） ----------

export const COLL_METHODS = ['find', 'findOne', 'aggregate', 'countDocuments', 'estimatedDocumentCount', 'count', 'distinct', 'getIndexes',
  'getIndexKeys', 'stats', 'dataSize', 'storageSize', 'totalIndexSize', 'totalSize', 'isCapped', 'latencyStats', 'explain', 'getName',
  'getFullName', 'insertOne', 'insertMany', 'updateOne', 'updateMany', 'replaceOne', 'deleteOne', 'deleteMany', 'findOneAndUpdate',
  'findOneAndReplace', 'findOneAndDelete', 'bulkWrite', 'createIndex', 'createIndexes', 'hideIndex', 'unhideIndex', 'dropIndex',
  'dropIndexes', 'drop', 'renameCollection', 'validate']

export const DB_METHODS = ['getCollection', 'getSiblingDB', 'getCollectionNames', 'getCollectionInfos', 'stats', 'getName', 'version',
  'serverStatus', 'hostInfo', 'serverBuildInfo', 'serverCmdLineOpts', 'hello', 'currentOp', 'getProfilingStatus', 'getLogComponents',
  'aggregate', 'getUsers', 'getUser', 'getRoles', 'getRole', 'createCollection', 'createView', 'dropDatabase', 'createUser', 'updateUser',
  'changeUserPassword', 'grantRolesToUser', 'revokeRolesFromUser', 'dropUser', 'createRole', 'updateRole', 'grantPrivilegesToRole',
  'revokePrivilegesFromRole', 'grantRolesToRole', 'revokeRolesFromRole', 'dropRole', 'killOp', 'setProfilingLevel', 'fsyncLock',
  'fsyncUnlock', 'runCommand', 'adminCommand']

export const CURSOR_METHODS = ['sort', 'limit', 'skip', 'projection', 'hint', 'collation', 'comment', 'maxTimeMS', 'batchSize',
  'allowDiskUse', 'min', 'max', 'returnKey', 'showRecordId', 'readPref', 'noCursorTimeout', 'toArray', 'pretty', 'explain', 'count',
  'size', 'itcount', 'readConcern']

export const RS_METHODS = ['status', 'conf', 'config', 'hello', 'stepDown']
export const SH_METHODS = ['status']

export const CONSTRUCTORS = ['ObjectId', 'ISODate', 'Date', 'NumberLong', 'NumberInt', 'NumberDecimal', 'Decimal128', 'Long', 'Int32',
  'Double', 'UUID', 'BinData', 'HexData', 'MD5', 'Timestamp', 'MinKey', 'MaxKey', 'RegExp', 'DBRef', 'Code']

/** 查询、更新、聚合阶段与表达式操作符（补全用，不全也不影响执行）。 */
export const OPERATORS = [
  // 查询
  '$eq', '$ne', '$gt', '$gte', '$lt', '$lte', '$in', '$nin', '$and', '$or', '$nor', '$not', '$exists', '$type', '$regex', '$options',
  '$elemMatch', '$size', '$all', '$mod', '$text', '$search', '$expr', '$jsonSchema', '$geoWithin', '$geoIntersects', '$near',
  '$nearSphere', '$bitsAllSet', '$bitsAnySet', '$comment',
  // 更新
  '$set', '$unset', '$inc', '$mul', '$min', '$max', '$rename', '$setOnInsert', '$currentDate', '$push', '$addToSet', '$pop', '$pull',
  '$pullAll', '$each', '$position', '$slice', '$sort', '$bit',
  // 聚合阶段
  '$match', '$project', '$group', '$sort', '$limit', '$skip', '$unwind', '$lookup', '$addFields', '$set', '$unset', '$count', '$facet',
  '$bucket', '$bucketAuto', '$sortByCount', '$replaceRoot', '$replaceWith', '$sample', '$out', '$merge', '$unionWith', '$graphLookup',
  '$densify', '$fill', '$setWindowFields', '$redact', '$geoNear', '$indexStats', '$collStats', '$documents', '$changeStream',
  // 表达式
  '$sum', '$avg', '$first', '$last', '$push', '$addToSet', '$min', '$max', '$cond', '$ifNull', '$switch', '$concat', '$substr',
  '$substrCP', '$toLower', '$toUpper', '$trim', '$split', '$strLenCP', '$dateToString', '$dateFromString', '$dateTrunc', '$year',
  '$month', '$dayOfMonth', '$hour', '$add', '$subtract', '$multiply', '$divide', '$round', '$abs', '$arrayElemAt', '$filter', '$map',
  '$reduce', '$size', '$in', '$indexOfArray', '$concatArrays', '$mergeObjects', '$objectToArray', '$arrayToObject', '$toString',
  '$toInt', '$toLong', '$toDouble', '$toDecimal', '$toDate', '$toObjectId', '$convert', '$literal', '$let', '$getField', '$setField',
  '$dateAdd', '$dateDiff', '$count', '$top', '$bottom', '$topN', '$bottomN', '$firstN', '$lastN', '$median', '$percentile',
  '$$ROOT', '$$CURRENT', '$$NOW', '$$REMOVE',
]

const KEYWORDS = new Set(['db', 'rs', 'sh', 'use', 'show', 'new', 'BEGIN', 'COMMIT', 'ROLLBACK', 'START', 'TRANSACTION', 'function', 'return', 'var', 'let', 'const', 'this'])
const CONSTRUCTOR_SET = new Set(CONSTRUCTORS)

// ---------- 高亮 ----------

interface State { comment: boolean; template: boolean; prevValue: boolean; afterDot: boolean }

const isWordStart = /[A-Za-z_$\u0080-￿]/
const wordRe = /^[A-Za-z_$\u0080-￿][\w$\u0080-￿]*/
const numRe = /^(?:0[xX][0-9a-fA-F]+|(?:\d+\.?\d*|\.\d+)(?:[eE][+-]?\d+)?)/

function readString(stream: StringStream, q: string): void {
  let esc = false
  while (!stream.eol()) {
    const c = stream.next()!
    if (esc) { esc = false; continue }
    if (c === '\\') { esc = true; continue }
    if (c === q) return
  }
}

function readTemplate(stream: StringStream, state: State): void {
  let esc = false
  while (!stream.eol()) {
    const c = stream.next()!
    if (esc) { esc = false; continue }
    if (c === '\\') { esc = true; continue }
    if (c === '`') { state.template = false; return }
  }
  state.template = true
}

/** 正则字面量（不跨行）；不是完整的正则时返回 false 且不前进。 */
function readRegex(stream: StringStream): boolean {
  const rest = stream.string.slice(stream.pos)
  const m = /^\/(?![*/])(?:\\.|\[(?:\\.|[^\]\\\n])*\]|[^/\\\n[])+\/[A-Za-z]*/.exec(rest)
  if (!m) return false
  stream.pos += m[0].length
  return true
}

function token(stream: StringStream, state: State): string | null {
  if (state.comment) {
    if (stream.skipTo('*/')) { stream.pos += 2; state.comment = false } else stream.skipToEnd()
    return 'comment'
  }
  if (state.template) {
    readTemplate(stream, state)
    state.prevValue = true
    return 'string'
  }
  if (stream.eatSpace()) return null
  const c = stream.peek()!
  if (c === '/' && stream.match('//')) { stream.skipToEnd(); return 'comment' }
  if (c === '/' && stream.match('/*')) {
    state.comment = true
    if (stream.skipTo('*/')) { stream.pos += 2; state.comment = false } else stream.skipToEnd()
    return 'comment'
  }
  if (c === '"' || c === "'") {
    stream.next()
    readString(stream, c)
    state.prevValue = true
    state.afterDot = false
    return 'string'
  }
  if (c === '`') {
    stream.next()
    readTemplate(stream, state)
    state.prevValue = true
    return 'string'
  }
  if (c === '/' && !state.prevValue && readRegex(stream)) {
    state.prevValue = true
    return 'regexp'
  }
  if (/\d/.test(c) || (c === '.' && /\d/.test(stream.string.charAt(stream.pos + 1)))) {
    if (stream.match(numRe)) {
      state.prevValue = true
      state.afterDot = false
      return 'number'
    }
  }
  if (isWordStart.test(c)) {
    const m = stream.match(wordRe) as RegExpMatchArray
    const w = m[0]
    const afterDot = state.afterDot
    state.afterDot = false
    state.prevValue = true
    const rest = stream.string.slice(stream.pos)
    if (afterDot) return /^\s*\(/.test(rest) ? 'method' : 'prop'
    if (w.startsWith('$')) return 'dollar'
    if (/^\s*:(?!:)/.test(rest) && !KEYWORDS.has(w)) return 'prop'
    if (w === 'true' || w === 'false') return 'bool'
    if (w === 'null' || w === 'undefined') return 'null'
    if (w === 'NaN' || w === 'Infinity') return 'number'
    if (KEYWORDS.has(w)) { state.prevValue = w === 'db' || w === 'rs' || w === 'sh' || w === 'this'; return 'keyword' }
    if (CONSTRUCTOR_SET.has(w)) return 'type'
    return /^\s*\(/.test(rest) ? 'method' : 'ident'
  }
  stream.next()
  state.afterDot = c === '.'
  if (c === ')' || c === ']' || c === '}') { state.prevValue = true; return 'bracket' }
  state.prevValue = false
  if (c === '(' || c === '[' || c === '{') return 'bracket'
  if (c === ',' || c === ';' || c === '.' || c === ':') return 'punctuation'
  return 'operator'
}

export const mongoLanguage = StreamLanguage.define<State>({
  name: 'mongo',
  startState: () => ({ comment: false, template: false, prevValue: false, afterDot: false }),
  copyState: (s) => ({ ...s }),
  token,
  tokenTable: {
    comment: t.comment,
    string: t.string,
    regexp: t.special(t.string),
    number: t.number,
    bool: t.bool,
    null: t.null,
    keyword: t.keyword,
    type: t.typeName,
    dollar: t.special(t.variableName),
    method: t.function(t.variableName),
    prop: t.propertyName,
    ident: t.variableName,
    bracket: t.bracket,
    punctuation: t.punctuation,
    operator: t.operator,
  },
  languageData: {
    commentTokens: { line: '//', block: { open: '/*', close: '*/' } },
    closeBrackets: { brackets: ['(', '[', '{', "'", '"', '`'] },
  },
})

// ---------- 补全 ----------

const identRe = /^[A-Za-z_$][\w$]*$/

const opt = (label: string, type: string, detail?: string, apply?: string): Completion => ({ label, type, detail, apply })

/** 当前语句里最后提到的集合（db.<集合>. / db.getCollection("…"). / db["…"].），给字段补全用。 */
export function collectionInContext(before: string): string | undefined {
  // 只看光标所在的语句：往回找到顶层的分号或空行为止（足够补全用，不必精确）
  const cut = Math.max(before.lastIndexOf(';'), before.lastIndexOf('\n\n'))
  const s = cut >= 0 ? before.slice(cut + 1) : before
  let found: string | undefined
  const re = /\bdb\s*(?:\.\s*([A-Za-z_$\u0080-￿][\w$\u0080-￿]*)|\.\s*getCollection\s*\(\s*(["'])((?:\\.|(?!\2).)*)\2\s*\)|\[\s*(["'])((?:\\.|(?!\4).)*)\4\s*\])\s*\./g
  let m: RegExpExecArray | null
  while ((m = re.exec(s))) {
    const name = m[1] ?? m[3] ?? m[5]
    if (name && !DB_METHODS.includes(name)) found = name
  }
  return found
}

/** 光标是否在对象字面量里字段名的位置（{ 或 , 之后，还没写冒号）。 */
function inKeyPosition(before: string): boolean {
  return /[{,]\s*[\w$\u0080-￿.]*$/.test(before) && openBrace(before) === '{'
}

/** 光标所在最内层还没闭合的括号。 */
function openBrace(before: string): string {
  const stack: string[] = []
  for (let i = 0; i < before.length; i++) {
    const c = before[i]
    if (c === '"' || c === "'" || c === '`') {
      const q = c
      i++
      while (i < before.length && before[i] !== q) { if (before[i] === '\\') i++; i++ }
      continue
    }
    if (c === '(' || c === '[' || c === '{') stack.push(c)
    else if ((c === ')' || c === ']' || c === '}') && stack.length) stack.pop()
  }
  return stack[stack.length - 1] || ''
}

/** 补全来源；schema 为结构快照 { 集合: [字段] }。 */
export function mongoCompletion(schema: Record<string, string[]> = {}): CompletionSource {
  const colls = Object.keys(schema).sort()
  return (ctx: CompletionContext): CompletionResult | null => {
    const pos = ctx.pos
    const before = ctx.state.sliceDoc(Math.max(0, pos - 4000), pos)
    // "$字段" 引用（聚合表达式里的字符串）
    const ref = /(["'])\$([\w.\u0080-￿]*)$/.exec(before)
    if (ref) {
      const coll = collectionInContext(before)
      const fields = (coll && schema[coll]) || []
      if (!fields.length) return null
      return { from: pos - ref[2].length - 1, options: fields.map((f) => opt('$' + f, 'property', coll)), validFor: /^\$[\w.\u0080-￿]*$/ }
    }
    // 字符串里不补全
    if (quoteOpen(before)) return null
    const word = ctx.matchBefore(/[\w$\u0080-￿]*/)
    const from = word ? word.from : pos
    const head = before.slice(0, before.length - (pos - from))
    // db.<集合 / 库方法>
    if (/\bdb\s*\.\s*$/.test(head)) {
      const options: Completion[] = colls.map((c) => identRe.test(c) ? opt(c, 'class', '') : opt(c, 'class', '', `getCollection(${JSON.stringify(c)})`))
      for (const m of DB_METHODS) options.push(opt(m, 'method', 'db'))
      return { from, options, validFor: /^[\w$\u0080-￿]*$/ }
    }
    // rs. / sh.
    if (/\brs\s*\.\s*$/.test(head)) return { from, options: RS_METHODS.map((m) => opt(m, 'method', 'rs')) }
    if (/\bsh\s*\.\s*$/.test(head)) return { from, options: SH_METHODS.map((m) => opt(m, 'method', 'sh')) }
    // 集合方法：db.<集合>. / db.getCollection("…"). / db["…"].
    if (/\bdb\s*(?:\.\s*[A-Za-z_$\u0080-￿][\w$\u0080-￿]*|\.\s*getCollection\s*\([^()]*\)|\[[^\]]*\])\s*\.\s*$/.test(head)
      && !/\bdb\s*\.\s*(?:getSiblingDB|getCollectionNames|getCollectionInfos|stats|getName|version)\s*\.\s*$/.test(head)) {
      return { from, options: COLL_METHODS.map((m) => opt(m, 'method', 'collection')), validFor: /^[\w$]*$/ }
    }
    // 游标方法：…).
    if (/\)\s*\.\s*$/.test(head)) return { from, options: CURSOR_METHODS.map((m) => opt(m, 'method', 'cursor')), validFor: /^[\w$]*$/ }
    // $ 操作符
    if (word && before.slice(from).startsWith('$')) {
      return { from, options: [...new Set(OPERATORS)].map((o) => opt(o, 'keyword')), validFor: /^\$[\w$]*$/ }
    }
    // 对象里的字段名
    if (inKeyPosition(before)) {
      const coll = collectionInContext(before)
      const fields = (coll && schema[coll]) || []
      const options = fields.map((f) => (/^[A-Za-z_$][\w$]*$/.test(f) ? opt(f, 'property', coll) : opt(f, 'property', coll, JSON.stringify(f))))
      if (!options.length && !ctx.explicit) return null
      return { from, options: [...options, ...[...new Set(OPERATORS)].map((o) => opt(o, 'keyword'))], validFor: /^[\w$\u0080-￿]*$/ }
    }
    if (!word || (word.from === word.to && !ctx.explicit)) return null
    // 语句开头、表达式里：db、use、show、构造器、常量
    const options: Completion[] = [opt('db', 'variable'), opt('rs', 'variable'), opt('sh', 'variable'), opt('use', 'keyword'), opt('show', 'keyword'),
      ...['true', 'false', 'null'].map((k) => opt(k, 'constant')), ...CONSTRUCTORS.map((c) => opt(c, 'type'))]
    return { from, options, validFor: /^[\w$\u0080-￿]*$/ }
  }
}

/** before 的末尾是否在没闭合的字符串里（只看最后一行，模板字符串除外）。 */
function quoteOpen(before: string): boolean {
  const lineText = before.slice(before.lastIndexOf('\n') + 1)
  let q = ''
  for (let i = 0; i < lineText.length; i++) {
    const c = lineText[i]
    if (q) {
      if (c === '\\') i++
      else if (c === q) q = ''
    } else if (c === '"' || c === "'") q = c
    else if (c === '/' && lineText[i + 1] === '/') return false
  }
  return q !== ''
}

/** 编辑器语言扩展：高亮 + 补全。 */
export function mongoExtension(schema?: Record<string, string[]>): Extension {
  return [mongoLanguage, mongoLanguage.data.of({ autocomplete: mongoCompletion(schema || {}) })]
}
