// es 语言的 CodeMirror 扩展：Dev Tools 格式的高亮（方法、路径、查询串、JSON 体、三引号字符串、注释）与补全
// （行首方法；请求行里的接口路径与索引名；请求体里的查询 DSL 关键字与当前请求索引的字段名）。
import { LanguageSupport, StreamLanguage, type StreamParser } from '@codemirror/language'
import type { Completion, CompletionContext, CompletionResult, CompletionSource } from '@codemirror/autocomplete'
import type { Extension } from '@codemirror/state'
import { completionContext, METHODS, type CompletionCtx } from './devtools'

interface State {
  inTriple: boolean
  blockComment: boolean
  /** 当前行是请求行 */
  lead: boolean
  /** 请求行的路径已经结束（遇到了空白） */
  pathDone: boolean
  pathStarted: boolean
  inQuery: boolean
  queryKey: boolean
}

const leadRe = /^\s*(GET|POST|PUT|DELETE|HEAD|PATCH)(?=\s|$)/i

const parser: StreamParser<State> = {
  name: 'es',
  startState: () => ({ inTriple: false, blockComment: false, lead: false, pathDone: false, pathStarted: false, inQuery: false, queryKey: true }),
  copyState: (s) => ({ ...s }),
  token(stream, st) {
    if (stream.sol()) {
      st.lead = false
      st.pathDone = false
      st.pathStarted = false
      st.inQuery = false
      st.queryKey = true
    }
    if (st.inTriple) {
      const i = stream.string.indexOf('"""', stream.pos)
      if (i < 0) { stream.skipToEnd(); return 'string' }
      stream.pos = i + 3
      st.inTriple = false
      return 'string'
    }
    if (st.blockComment) {
      const i = stream.string.indexOf('*/', stream.pos)
      if (i < 0) { stream.skipToEnd(); return 'comment' }
      stream.pos = i + 2
      st.blockComment = false
      return 'comment'
    }
    if (stream.sol()) {
      if (stream.match(/^\s*(#|\/\/).*/)) return 'comment'
      if (stream.match(leadRe)) { st.lead = true; return 'keyword' }
    }
    if (st.lead) {
      if (stream.eatSpace()) {
        if (st.pathStarted) st.pathDone = true
        return null
      }
      if (stream.match(/^(#|\/\/).*/)) return 'comment'
      if (st.pathDone) { stream.skipToEnd(); return 'invalid' }
      st.pathStarted = true
      if (st.inQuery) {
        if (stream.eat('&')) { st.queryKey = true; return 'operator' }
        if (stream.eat('=')) { st.queryKey = false; return 'operator' }
        if (stream.match(/^[^&=\s]+/)) return st.queryKey ? 'propertyName' : 'string'
        stream.next()
        return null
      }
      if (stream.eat('?')) { st.inQuery = true; st.queryKey = true; return 'operator' }
      if (stream.eat('/')) return 'punctuation'
      if (stream.match(/^_[^/?\s]*/)) return 'variableName.function'
      if (stream.match(/^[^/?\s]+/)) return 'typeName'
      stream.next()
      return null
    }
    if (stream.eatSpace()) return null
    if (stream.match('"""')) {
      const i = stream.string.indexOf('"""', stream.pos)
      if (i < 0) { stream.skipToEnd(); st.inTriple = true } else stream.pos = i + 3
      return 'string'
    }
    if (stream.match(/^"(?:[^"\\]|\\.)*"?/)) {
      return /^\s*:/.test(stream.string.slice(stream.pos)) ? 'propertyName' : 'string'
    }
    if (stream.match('//') || stream.eat('#')) { stream.skipToEnd(); return 'comment' }
    if (stream.match('/*')) {
      const i = stream.string.indexOf('*/', stream.pos)
      if (i < 0) { stream.skipToEnd(); st.blockComment = true } else stream.pos = i + 2
      return 'comment'
    }
    if (stream.match(/^-?\d+(?:\.\d+)?(?:[eE][+-]?\d+)?/)) return 'number'
    if (stream.match(/^(?:true|false)\b/)) return 'bool'
    if (stream.match(/^null\b/)) return 'null'
    const c = stream.next()
    if (c === '{' || c === '}' || c === '[' || c === ']') return 'bracket'
    if (c === ',' || c === ':') return 'punctuation'
    return null
  },
  languageData: {
    commentTokens: { line: '#' },
    closeBrackets: { brackets: ['(', '[', '{', '"'] },
  },
}

/** es 语言（无补全；只读预览与 JSON 编辑器用）。 */
export const esLanguage = StreamLanguage.define(parser)

// ---------- 补全 ----------

const ROOT_APIS = ['_search', '_count', '_msearch', '_mget', '_bulk', '_sql', '_query', '_cat/', '_cluster/', '_nodes/', '_tasks', '_mapping', '_settings',
  '_alias', '_aliases', '_stats', '_refresh', '_flush', '_forcemerge', '_cache/clear', '_reindex', '_index_template/', '_component_template/', '_template/',
  '_data_stream/', '_resolve/index/', '_ingest/pipeline/', '_scripts/', '_security/', '_snapshot/', '_ilm/', '_license', '_field_caps', '_analyze',
  '_validate/query', '_pit', '_search/scroll', '_async_search', '_render/template', '_plugins/_sql', '_plugins/_security/api/']

const INDEX_APIS = ['_search', '_count', '_doc/', '_create/', '_update/', '_mapping', '_settings', '_alias/', '_stats', '_refresh', '_flush', '_forcemerge',
  '_cache/clear', '_open', '_close', '_delete_by_query', '_update_by_query', '_field_caps', '_validate/query', '_explain/', '_termvectors/', '_mget',
  '_msearch', '_bulk', '_pit', '_rollover', '_clone/', '_shrink/', '_split/', '_segments', '_recovery', '_ilm/explain', '_search_shards', '_analyze',
  '_source/', '_search/template', '_block/write']

const SUB_APIS: Record<string, string[]> = {
  _cat: ['indices', 'aliases', 'allocation', 'count', 'fielddata', 'health', 'nodes', 'pending_tasks', 'plugins', 'recovery', 'repositories', 'segments',
    'shards', 'snapshots', 'tasks', 'templates', 'thread_pool', 'master', 'nodeattrs', 'component_templates'],
  _cluster: ['health', 'state', 'stats', 'settings', 'pending_tasks', 'allocation/explain', 'reroute'],
  _nodes: ['stats', 'info', 'hot_threads', 'usage', '_local'],
  _security: ['user', 'role', 'role_mapping', 'api_key', '_authenticate', 'privilege', '_query/api_key'],
  _ingest: ['pipeline', 'processor/grok'],
  _ilm: ['policy', 'status', 'explain'],
  _plugins: ['_sql', '_ppl', '_security/api/internalusers', '_security/api/roles', '_security/api/rolesmapping', '_security/authinfo'],
}

const DSL_KEYS = ['query', 'bool', 'must', 'must_not', 'should', 'filter', 'minimum_should_match', 'match', 'match_all', 'match_none', 'match_phrase',
  'match_phrase_prefix', 'multi_match', 'query_string', 'simple_query_string', 'term', 'terms', 'terms_set', 'range', 'exists', 'prefix', 'wildcard',
  'regexp', 'fuzzy', 'ids', 'nested', 'has_child', 'has_parent', 'geo_distance', 'geo_bounding_box', 'script', 'script_score', 'function_score',
  'dis_max', 'constant_score', 'boosting', 'more_like_this', 'knn', 'size', 'from', 'sort', '_source', 'fields', 'stored_fields', 'docvalue_fields',
  'script_fields', 'track_total_hits', 'track_scores', 'timeout', 'highlight', 'aggs', 'aggregations', 'post_filter', 'collapse', 'search_after', 'pit',
  'runtime_mappings', 'explain', 'profile', 'version', 'seq_no_primary_term', 'min_score', 'suggest', 'rescore', 'indices_boost', 'date_histogram',
  'histogram', 'avg', 'sum', 'min', 'max', 'stats', 'extended_stats', 'cardinality', 'value_count', 'percentiles', 'top_hits', 'filters', 'composite',
  'significant_terms', 'date_range', 'missing', 'global', 'bucket_sort', 'bucket_script', 'field', 'order', 'interval', 'calendar_interval',
  'fixed_interval', 'format', 'time_zone', 'gte', 'gt', 'lte', 'lt', 'boost', 'operator', 'analyzer', 'fuzziness', 'slop', 'default_operator',
  'default_field', 'path', 'source', 'lang', 'params', 'mappings', 'settings', 'properties', 'type', 'number_of_shards', 'number_of_replicas', 'aliases',
  'index_patterns', 'template', 'priority', 'composed_of', 'is_write_index', 'actions', 'add', 'remove', 'index', 'alias', 'doc', 'upsert',
  'doc_as_upsert', 'conflicts', 'dest', 'max_docs', 'slice', 'keep_alive', 'id', 'cursor', 'fetch_size', 'columnar', 'refresh_interval']

/** 只给字段名的键（它们的值是字段名，或它们的子键是字段名）。 */
const FIELD_PARENTS = new Set(['match', 'match_phrase', 'match_phrase_prefix', 'term', 'terms', 'range', 'prefix', 'wildcard', 'regexp', 'fuzzy', 'sort',
  'properties', 'fields', 'highlight', 'terms_set'])
const FIELD_VALUE_KEYS = new Set(['field', 'fields', 'path', 'default_field', '_source', 'docvalue_fields', 'stored_fields'])

/** 索引表达式（逗号分隔、* 通配）匹配到的字段并集。 */
export function fieldsFor(schema: Record<string, string[]>, expr: string | undefined): string[] {
  if (!expr) return []
  const out = new Set<string>()
  for (const part of expr.split(',')) {
    const p = part.trim()
    if (!p || p.startsWith('-')) continue
    const re = new RegExp('^' + p.replace(/[.+^${}()|[\]\\]/g, '\\$&').replace(/\*/g, '.*').replace(/\?/g, '.') + '$')
    for (const [name, fields] of Object.entries(schema)) if (p === '_all' || re.test(name)) for (const f of fields) out.add(f)
  }
  return [...out].sort()
}

/** 路径补全的候选：根层是接口与索引名，索引后面是索引接口，_cat/ 等后面是子接口。 */
export function pathOptions(c: CompletionCtx, schema: Record<string, string[]>): string[] {
  const segs = c.segments || []
  if (!segs.length) return [...ROOT_APIS, ...Object.keys(schema).sort()]
  if (segs.length === 1 && !segs[0].startsWith('_')) return INDEX_APIS
  const head = segs[0] === '_xpack' ? segs[1] : segs[0]
  if (segs.length === 1 && SUB_APIS[head]) return SUB_APIS[head]
  if (segs.length === 2 && head === '_cat') return Object.keys(schema).sort()
  return []
}

function opts(labels: string[], type: string, detail?: string): Completion[] {
  return labels.map((label) => ({ label, type, detail }))
}

/** 补全源：schema 为结构快照（索引 / 别名 / 数据流 → 字段）。 */
export function esCompletion(schema: Record<string, string[]>): CompletionSource {
  return (ctx: CompletionContext): CompletionResult | null => {
    const doc = ctx.state.doc
    const from = Math.max(0, ctx.pos - 200_000)
    const text = doc.sliceString(from, ctx.pos)
    const c = completionContext(text, text.length)
    const base = from
    switch (c.kind) {
      case 'method':
        if (!c.prefix && !ctx.explicit) return null
        return { from: base + c.from, options: METHODS.map((m) => ({ label: m, type: 'keyword', apply: m + ' ' })), validFor: /^[A-Za-z]*$/ }
      case 'path': {
        const list = pathOptions(c, schema)
        if (!list.length) return null
        const names = new Set(Object.keys(schema))
        return { from: base + c.from, options: list.map((l) => ({ label: l, type: names.has(l) ? 'variable' : 'function' })), validFor: /^[^/\s?]*$/ }
      }
      case 'key': {
        if (!c.prefix && !ctx.explicit && !c.quoted) return null
        const fields = fieldsFor(schema, c.index)
        const list = c.key && FIELD_PARENTS.has(c.key) ? [...opts(fields, 'property', 'field'), ...opts(DSL_KEYS, 'keyword')] : [...opts(DSL_KEYS, 'keyword'), ...opts(fields, 'property', 'field')]
        const seen = new Set<string>()
        const options = list.filter((o) => (seen.has(o.label) ? false : (seen.add(o.label), true)))
        if (!c.quoted) for (const o of options) o.apply = `"${o.label}": `
        return { from: base + c.from, options, validFor: c.quoted ? /^[^"]*$/ : /^[A-Za-z0-9_.]*$/ }
      }
      case 'value': {
        if (!c.key || !FIELD_VALUE_KEYS.has(c.key)) return null
        const fields = fieldsFor(schema, c.index)
        if (!fields.length) return null
        return { from: base + c.from, options: opts(fields, 'property', 'field'), validFor: /^[^"]*$/ }
      }
    }
    return null
  }
}

/** 控制台用的语言扩展（带补全）。 */
export function esExtension(schema?: Record<string, string[]>): Extension {
  return new LanguageSupport(esLanguage, [esLanguage.data.of({ autocomplete: esCompletion(schema || {}) })])
}
