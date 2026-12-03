// Redis 控制台的编辑器语言：着色（命令名、引号字符串、数字、语句开头的 # 注释、续行）、命令名与子命令补全、
// 键名补全（补全接口给的键与前缀）、哈希字段补全、命令参数提示（光标所在参数高亮）。
import { StreamLanguage, type StringStream } from '@codemirror/language'
import { EditorState, StateField, type Extension } from '@codemirror/state'
import { EditorView, showTooltip, type Tooltip } from '@codemirror/view'
import type { Completion, CompletionContext, CompletionResult } from '@codemirror/autocomplete'
import { REDIS_COMMANDS, type RedisCommandDef } from './commands'
import { argAt, keyArg, parseArgs, statementAround, type Token } from './syntax'
import type { Statement } from '../registry'
import { i18n, isZh } from '@/i18n'

// ---------- 命令表索引 ----------

const byName = new Map<string, RedisCommandDef>()
/** 有子命令的主命令 → 子命令 */
const subcommands = new Map<string, RedisCommandDef[]>()
for (const c of REDIS_COMMANDS) {
  byName.set(c.name, c)
  const sp = c.name.indexOf(' ')
  if (sp > 0) {
    const main = c.name.slice(0, sp)
    const list = subcommands.get(main) || []
    list.push(c)
    subcommands.set(main, list)
  }
}

/** 按已输入的参数找命令：先试「主命令 子命令」，再试单个命令名。返回命令与它占的参数个数。 */
export function findCommand(tokens: { value: string }[]): { def: RedisCommandDef; words: number } | undefined {
  if (!tokens.length) return undefined
  const main = tokens[0].value.toUpperCase()
  if (tokens.length > 1 && subcommands.has(main)) {
    const d = byName.get(main + ' ' + tokens[1].value.toUpperCase())
    if (d) return { def: d, words: 2 }
  }
  const d = byName.get(main)
  return d ? { def: d, words: 1 } : undefined
}

const summaryOf = (d: RedisCommandDef) => (!isZh() && d.summary_en) || d.summary

// ---------- 执行前确认 ----------

/**
 * 控制台执行前要确认的命令（docs/drivers/redis.md §6.4）：命令表里「必须确认」的（FLUSHALL、FLUSHDB、CONFIG SET、SWAPDB…）
 * 任何环境都问；只有危险提示的（XGROUP DESTROY、ACL SETUSER…）只在生产库问。禁止的命令由服务端拒绝，这里不管。
 */
export function confirmNeeded(stmts: Statement[], prod: boolean): { title: string; message: string } | undefined {
  const hits: RedisCommandDef[] = []
  for (const s of stmts) {
    const f = findCommand(parseArgs(s.text).tokens)
    if (f && (f.def.danger === 'confirm' || (prod && f.def.danger === 'dangerous')) && !hits.includes(f.def)) hits.push(f.def)
  }
  if (!hits.length) return undefined
  const t = i18n.global.t
  return { title: t('redis.console.confirmTitle'), message: hits.map((d) => `${d.name}  ${summaryOf(d)}`).join('\n') }
}

// ---------- 参数写法 ----------

/** 参数写法的一项：普通参数或方括号里的可选组（end 为写法里的位置，用来高亮）。 */
export interface SyntaxItem { text: string; start: number; end: number; optional: boolean; repeat: boolean }

/** 把参数写法切成顶层的项（方括号整组算一项，`...` 表示可以重复）。 */
export function syntaxItems(args: string): SyntaxItem[] {
  const out: SyntaxItem[] = []
  let i = 0
  const n = args.length
  while (i < n) {
    while (i < n && args[i] === ' ') i++
    if (i >= n) break
    const start = i
    if (args[i] === '[') {
      let depth = 0
      for (; i < n; i++) {
        if (args[i] === '[') depth++
        else if (args[i] === ']' && --depth === 0) { i++; break }
      }
      const text = args.slice(start, i)
      out.push({ text, start, end: i, optional: true, repeat: /\.\.\.\s*\]$/.test(text) })
    } else {
      while (i < n && args[i] !== ' ') i++
      const text = args.slice(start, i)
      if (text === '...' && out.length) {
        out[out.length - 1].repeat = true
        out[out.length - 1].end = i
        continue
      }
      out.push({ text, start, end: i, optional: false, repeat: false })
    }
  }
  return out
}

/** 第 idx 个参数（0 起，不含命令名）对应写法里的哪一项；可选项之后的位置无法确定时返回最后一个可选项或空。 */
export function itemAt(items: SyntaxItem[], idx: number): { item: SyntaxItem; name: string } | undefined {
  const required = items.filter((x) => !x.optional)
  // 必填参数都在可选项之前时按位置对应
  const firstOpt = items.findIndex((x) => x.optional)
  const leading = firstOpt < 0 ? items : items.slice(0, firstOpt)
  if (idx < leading.length) return { item: leading[idx], name: leading[idx].text }
  const rest = idx - leading.length
  // 末尾的重复组（[key ...]、[field value ...]）：组里的词循环对应
  const last = items[items.length - 1]
  if (last && last.repeat && last.optional && firstOpt === items.length - 1) {
    const words = last.text.replace(/^\[|\]$/g, '').replace(/\.\.\./g, '').split(/\s+/).filter(Boolean)
    if (words.length) return { item: last, name: words[rest % words.length] }
  }
  if (required.length === leading.length && firstOpt >= 0) return { item: items[firstOpt], name: '' }
  return undefined
}

const KEY_WORDS = new Set(['key', 'source', 'destination', 'newkey', 'destkey', 'srckey', 'dstkey'])

/** 参数的角色：键名（补全键）、哈希字段（补全该键的字段）、其他。 */
export function argRole(def: RedisCommandDef, idx: number): 'key' | 'field' | '' {
  const it = itemAt(syntaxItems(def.args), idx)
  if (!it) return ''
  if (KEY_WORDS.has(it.name)) return 'key'
  if (it.name === 'field' && def.group === 'hash') return 'field'
  return ''
}

// ---------- 着色 ----------

interface St { index: number; cmd: string; quote: string; cont: boolean }

function readQuoted(stream: StringStream, st: St) {
  while (!stream.eol()) {
    const c = stream.next()
    if (st.quote === '"' && c === '\\') { if (!stream.eol()) stream.next(); continue }
    if (st.quote === "'" && c === '\\' && stream.peek() === "'") { stream.next(); continue }
    if (c === st.quote) { st.quote = ''; return }
  }
}

const parser = {
  name: 'redis',
  startState: (): St => ({ index: 0, cmd: '', quote: '', cont: false }),
  copyState: (s: St): St => ({ ...s }),
  token(stream: StringStream, st: St): string | null {
    if (stream.sol()) {
      // 新的一行：不在引号里、上一行不是续行时开始新命令
      if (!st.quote && !st.cont) { st.index = 0; st.cmd = '' }
      st.cont = false
    }
    if (st.quote) {
      readQuoted(stream, st)
      return 'string'
    }
    if (stream.eatSpace()) return null
    if (st.index === 0 && stream.peek() === '#') {
      stream.skipToEnd()
      return 'comment'
    }
    if (stream.match(/^\\$/)) {
      st.cont = true
      return 'meta'
    }
    const ch = stream.peek()
    if (ch === '"' || ch === "'") {
      st.index++
      st.quote = ch
      stream.next()
      readQuoted(stream, st)
      return 'string'
    }
    const m = stream.match(/^(?:[^\s"'\\]|\\(?!$))+/) as RegExpMatchArray | null
    if (!m) { stream.next(); return null }
    const word = m[0].toUpperCase()
    const idx = st.index++
    if (idx === 0) {
      st.cmd = word
      const d = byName.get(word)
      if (d?.danger === 'forbidden') return 'error'
      return d || subcommands.has(word) ? 'keyword' : null
    }
    if (idx === 1 && subcommands.has(st.cmd)) {
      const d = byName.get(st.cmd + ' ' + word)
      if (d) return d.danger === 'forbidden' ? 'error' : 'keyword'
    }
    if (/^[-+]?\d+(\.\d+)?$/.test(m[0])) return 'number'
    return null
  },
  languageData: { commentTokens: { line: '#' } },
}

export const redisLanguage = StreamLanguage.define(parser)

// ---------- 补全 ----------

const kindMark = (d: RedisCommandDef) => {
  const t = i18n.global.t
  if (d.danger === 'forbidden') return t('redis.lang.forbidden')
  if (d.danger === 'confirm' || d.danger === 'dangerous') return t('redis.lang.danger')
  return d.kind === 'read' ? t('redis.lang.read') : d.kind === 'tx' || d.kind === 'session' ? '' : t('redis.lang.write')
}

function commandOption(d: RedisCommandDef, label = d.name): Completion {
  const mark = kindMark(d)
  return {
    label,
    type: 'keyword',
    detail: [d.group, mark].filter(Boolean).join(' · '),
    info: () => {
      const el = document.createElement('div')
      el.className = 'cm-redis-info'
      const sig = document.createElement('code')
      sig.textContent = d.name + (d.args ? ' ' + d.args : '')
      const p = document.createElement('div')
      p.textContent = summaryOf(d)
      el.append(sig, p)
      return el
    },
    boost: d.danger === 'forbidden' ? -10 : 0,
  }
}

const commandOptions: Completion[] = REDIS_COMMANDS.map((d) => commandOption(d))

/** 补全来源：schema 为补全接口的结构快照（键或键前缀 → 哈希字段）。 */
export function completionSource(schema: Record<string, string[]>) {
  const keys = Object.keys(schema)
  return (ctx: CompletionContext): CompletionResult | null => {
    const text = ctx.state.doc.toString()
    const st = statementAround(text, ctx.pos)
    const line = ctx.state.doc.lineAt(ctx.pos)
    const before = text.slice(line.from, ctx.pos)
    let tokens: Token[] = []
    let index = 0
    let prefix = ''
    let inQuote = false
    if (st) {
      const a = argAt(st.text, ctx.pos - st.start)
      tokens = a.tokens
      index = a.index
      prefix = a.prefix
      inQuote = !!a.inToken?.quoted
    } else {
      // 空行：只有显式请求（Ctrl+Space）或开始输入时给命令
      if (before.trim().startsWith('#')) return null
      prefix = before.trim()
      if (!prefix && !ctx.explicit) return null
    }
    if (inQuote) return null
    const from = ctx.pos - prefix.length
    if (index === 0) {
      if (!prefix && !ctx.explicit) return null
      return { from, options: commandOptions, validFor: /^[\w.-]*$/ }
    }
    const main = tokens[0]?.value.toUpperCase() || ''
    if (index === 1 && subcommands.has(main)) {
      const subs = subcommands.get(main)!
      return { from, options: subs.map((d) => commandOption(d, d.name.slice(main.length + 1))), validFor: /^[\w.-]*$/ }
    }
    const found = findCommand(tokens)
    if (!found) return null
    const role = argRole(found.def, index - found.words)
    if (role === 'key') {
      if (!keys.length) return null
      return { from, options: keys.map((k) => ({ label: keyArg(k), type: k.endsWith(':') ? 'namespace' : 'variable', detail: schema[k]?.length ? `${schema[k].length}` : undefined })), validFor: /^[^\s"']*$/ }
    }
    if (role === 'field') {
      const key = tokens[found.words]?.value
      const fields = key !== undefined ? schema[key] : undefined
      if (!fields?.length) return null
      return { from, options: fields.map((f) => ({ label: keyArg(f), type: 'property' })), validFor: /^[^\s"']*$/ }
    }
    return null
  }
}

// ---------- 参数提示 ----------

function hintFor(state: EditorState): Tooltip | null {
  const sel = state.selection.main
  // 只读的代码预览（提交前的命令预览等）不显示参数提示
  if (!sel.empty || state.readOnly || state.doc.length > 200_000) return null
  const text = state.doc.toString()
  const st = statementAround(text, sel.head)
  if (!st) return null
  const { index, tokens } = argAt(st.text, sel.head - st.start)
  const found = findCommand(tokens)
  if (!found) return null
  const argIdx = index - found.words
  if (argIdx < 0) return null
  const items = syntaxItems(found.def.args)
  const cur = itemAt(items, argIdx)
  const def = found.def
  return {
    pos: st.start + tokens[0].start,
    above: true,
    strictSide: false,
    arrow: false,
    create: () => {
      const dom = document.createElement('div')
      dom.className = 'cm-redis-hint'
      const name = document.createElement('b')
      name.textContent = def.name
      dom.append(name)
      for (const it of items) {
        const s = document.createElement('span')
        s.textContent = it.text
        if (cur && cur.item === it) s.className = 'on'
        dom.append(' ', s)
      }
      const sum = document.createElement('div')
      sum.className = 'sum'
      sum.textContent = summaryOf(def)
      dom.append(sum)
      return { dom }
    },
  }
}

const hintField = StateField.define<Tooltip | null>({
  create: (s) => hintFor(s),
  update(v, tr) {
    if (!tr.docChanged && !tr.selection) return v
    return hintFor(tr.state)
  },
  provide: (f) => showTooltip.from(f),
})

const hintTheme = EditorView.baseTheme({
  '.cm-tooltip .cm-redis-hint': { padding: '4px 10px', fontFamily: 'var(--font-mono)', fontSize: '12px', maxWidth: '640px', whiteSpace: 'normal', lineHeight: '1.6' },
  '.cm-redis-hint b': { color: 'var(--cm-kw)', fontWeight: '600' },
  '.cm-redis-hint span': { color: 'var(--text-2)' },
  '.cm-redis-hint span.on': { color: 'var(--text)', fontWeight: '600', textDecoration: 'underline', textUnderlineOffset: '3px' },
  '.cm-redis-hint .sum': { fontFamily: 'var(--font-ui)', color: 'var(--text-3)', fontSize: '11.5px' },
  '.cm-tooltip .cm-redis-info': { padding: '6px 10px', maxWidth: '420px', fontSize: '12px', lineHeight: '1.55' },
  '.cm-redis-info code': { display: 'block', fontFamily: 'var(--font-mono)', marginBottom: '4px', whiteSpace: 'pre-wrap' },
})

/** 编辑器扩展：语言、补全、参数提示。 */
export function redisExtension(schema?: Record<string, string[]>): Extension {
  return [redisLanguage, redisLanguage.data.of({ autocomplete: completionSource(schema || {}) }), hintField, hintTheme]
}
