import { describe, expect, it } from 'vitest'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { EditorState } from '@codemirror/state'
import { ensureSyntaxTree } from '@codemirror/language'
import { languageFor } from '@/drivers'
import { browseRequest, completionContext, dangerOf, formatES, formatRequest, hasComment, parseRequest, scanJSON, splitES, splitPath } from './devtools'
import { esLanguage, fieldsFor, pathOptions } from './lang'
import { cellOf, docChanges, sameJSON } from './docdiff'
import { buildProperties, flattenSettings, indexNameOK, isDynamic, mappingTree, settingValue, templateRef } from './forms'
import { rowKey } from './ui'

const casesPath = fileURLToPath(new URL('../../../../lemi-service/internal/driver/elasticsearch/testdata/devtools_cases.json', import.meta.url))
const cases: { name: string; input: string; statements: string[]; startLines?: number[] }[] = JSON.parse(readFileSync(casesPath, 'utf8'))

describe('与服务端共用的切分用例', () => {
  it('用例都在', () => expect(cases.length).toBeGreaterThanOrEqual(25))
  for (const c of cases) {
    it(c.name, () => {
      const got = splitES(c.input)
      expect(got.map((s) => s.text)).toEqual(c.statements)
      for (const s of got) expect(c.input.slice(s.start, s.end)).toBe(s.text)
      if (c.startLines) expect(got.map((s) => s.startLine)).toEqual(c.startLines)
    })
  }
})

describe('语言登记', () => {
  const es = languageFor('es')
  it('切分、光标所在语句、格式化、确认、示例', () => {
    expect(es.split).toBe(splitES)
    expect(es.statementAt('GET a\n\nPOST b\n{"x": 1}', 12)?.text).toBe('POST b\n{"x": 1}')
    expect(es.format).toBeDefined()
    expect(es.danger!('DELETE logs-2024')).toContain('logs-2024')
    expect(es.danger!('GET logs/_search')).toBe('')
    expect(es.example).toBeTruthy()
    expect(() => es.extension({ logs: ['message', 'level'] })).not.toThrow()
  })
  it('在控制台打开：筛选条件转成 _search', () => {
    expect(browseRequest('logs', '')).toBe('GET logs/_search\n' + JSON.stringify({ query: { match_all: {} }, size: 100 }, null, 2))
    expect(JSON.parse(browseRequest('logs', 'status:500').split('\n').slice(1).join('\n')).query).toEqual({ query_string: { query: 'status:500' } })
    expect(JSON.parse(browseRequest('logs', '{"query": {"term": {"a": 1}}}').split('\n').slice(1).join('\n')).query).toEqual({ term: { a: 1 } })
    expect(JSON.parse(browseRequest('logs', '{"term": {"a": 1}}').split('\n').slice(1).join('\n')).query).toEqual({ term: { a: 1 } })
  })
})

describe('请求行', () => {
  it('方法、路径、查询串、各段解码', () => {
    expect(parseRequest('get /logs-*/_search?size=1&q=a:b\n{}')).toMatchObject({ method: 'GET', path: '/logs-*/_search', query: 'size=1&q=a:b', segments: ['logs-*', '_search'], body: '{}' })
    expect(parseRequest('GET _search # 注释')).toMatchObject({ path: '_search', query: '' })
    expect(parseRequest('GET # 注释')).toMatchObject({ path: '', segments: [] })
    expect(parseRequest('GET %E7%B4%A2%E5%BC%95/_count')?.segments).toEqual(['索引', '_count'])
    expect(parseRequest('{"a": 1}')).toBeNull()
  })
  it('索引表达式与接口', () => {
    expect(splitPath(['logs', '_doc', '1'])).toEqual({ index: 'logs', api: ['_doc', '1'] })
    expect(splitPath(['_cat', 'indices'])).toEqual({ index: '', api: ['_cat', 'indices'] })
    expect(splitPath(['_xpack', 'security', 'user'])).toEqual({ index: '', api: ['_security', 'user'] })
    expect(splitPath(['_all', '_search'])).toEqual({ index: '_all', api: ['_search'] })
  })
})

describe('需要确认的请求', () => {
  const k = (s: string) => dangerOf(s).kind
  it('删除索引、数据流、模板、别名', () => {
    expect(dangerOf('DELETE logs-2024')).toEqual({ kind: 'delete_index', target: 'logs-2024' })
    expect(k('DELETE /a,b/')).toBe('delete_index')
    expect(k('DELETE *')).toBe('delete_index')
    expect(k('DELETE _all')).toBe('delete_index')
    expect(k('DELETE logs/_doc/1')).toBe('')
    expect(k('delete _data_stream/logs-app')).toBe('delete_datastream')
    expect(k('DELETE _index_template/t1')).toBe('delete_template')
    expect(k('DELETE _component_template/c1')).toBe('delete_template')
    expect(k('DELETE _template/old')).toBe('delete_template')
    expect(k('DELETE logs/_alias/current')).toBe('delete_alias')
    expect(k('DELETE _pit\n{"id": "x"}')).toBe('')
    expect(k('DELETE _search/scroll')).toBe('')
  })
  it('清空、关闭、集群设置、安全、快照', () => {
    expect(k('POST logs/_delete_by_query\n{"query": {"match_all": {}}}')).toBe('delete_by_query')
    expect(k('POST logs/_close')).toBe('close_index')
    expect(k('POST logs/_open')).toBe('')
    expect(k('PUT _cluster/settings\n{"persistent": {}}')).toBe('cluster_settings')
    expect(k('GET _cluster/settings')).toBe('')
    expect(k('POST _security/api_key\n{"name": "k"}')).toBe('security')
    expect(k('PUT _security/user/alice\n{"password": "x"}')).toBe('security')
    expect(k('POST _security/_query/api_key\n{}')).toBe('')
    expect(k('POST _security/user/_has_privileges\n{}')).toBe('')
    expect(k('GET _security/user')).toBe('')
    expect(k('PATCH _plugins/_security/api/internalusers\n[]')).toBe('security')
    expect(k('PUT _opendistro/_security/api/roles/r\n{}')).toBe('security')
    expect(k('PUT _xpack/security/user/bob\n{}')).toBe('security')
    expect(k('PUT _snapshot/repo\n{"type": "fs"}')).toBe('snapshot')
    expect(k('POST _snapshot/repo/snap/_restore')).toBe('snapshot')
    expect(k('GET _snapshot/repo/_all')).toBe('')
    expect(k('POST logs/_search\n{}')).toBe('')
    expect(k('PUT logs\n{}')).toBe('')
  })
})

describe('格式化', () => {
  it('JSON 体缩进 2 格，请求行原样，数字保留原文', () => {
    expect(formatRequest('GET logs/_search # 全部\n{"query":{"match_all":{}},"size":10,"n":9007199254740993,"f":1.50}'))
      .toBe('GET logs/_search # 全部\n{\n  "query": {\n    "match_all": {}\n  },\n  "size": 10,\n  "n": 9007199254740993,\n  "f": 1.50\n}')
    expect(formatRequest('POST x/_doc\n{"tags": ["a", "b"], "e": [], "s": "a\\"b"}')).toBe('POST x/_doc\n{\n  "tags": [\n    "a",\n    "b"\n  ],\n  "e": [],\n  "s": "a\\"b"\n}')
  })
  it('NDJSON 接口每个 JSON 一行', () => {
    expect(formatRequest('POST _bulk\n{ "index" : { "_index" : "a" } }\n{\n  "x": 1\n}')).toBe('POST _bulk\n{"index":{"_index":"a"}}\n{"x":1}')
    expect(formatRequest('GET _msearch\n{}\n{"query": {"match_all": {}}}')).toBe('GET _msearch\n{}\n{"query":{"match_all":{}}}')
  })
  it('有注释、三引号、不合法 JSON 或多个值时原样', () => {
    for (const s of ['GET a/_search\n{\n  // 注释\n  "size": 1\n}', 'GET a/_search\n{"size": 1 # x\n}', 'POST _sql\n{"query": """SELECT 1"""}',
      'GET a/_search\n{"size": }', 'GET a/_search\n{} {}', 'GET a/_search\n{"a": 01}', 'GET _search']) expect(formatRequest(s), s).toBe(s)
  })
  it('整段：只替换请求，注释与空行不动', () => {
    const src = '# 头\nGET a/_search\n{"size":1}\n\n# 中间\nPOST b/_doc\n{"x":1}\n'
    expect(formatES(src)).toBe('# 头\nGET a/_search\n{\n  "size": 1\n}\n\n# 中间\nPOST b/_doc\n{\n  "x": 1\n}\n')
    expect(formatES('GET a\r\n{"x":1}')).toBe('GET a\r\n{\r\n  "x": 1\r\n}')
  })
  it('注释检测不受字符串影响', () => {
    expect(hasComment('{"url": "http://x#y"}')).toBe(false)
    expect(hasComment('{"a": 1} // x')).toBe(true)
    expect(hasComment('{"a": /* x */ 1}')).toBe(true)
  })
})

describe('补全上下文', () => {
  const at = (src: string) => completionContext(src.replace('|', ''), src.indexOf('|'))
  it('行首写方法', () => {
    expect(at('GE|')).toMatchObject({ kind: 'method', prefix: 'GE', from: 0 })
    expect(at('GET a\n{}\n\nPO|')).toMatchObject({ kind: 'method', prefix: 'PO' })
    expect(at('|')).toMatchObject({ kind: 'method', prefix: '' })
  })
  it('请求行写路径', () => {
    expect(at('GET |')).toMatchObject({ kind: 'path', prefix: '', segments: [] })
    expect(at('GET lo|')).toMatchObject({ kind: 'path', prefix: 'lo', from: 4 })
    expect(at('GET logs/_se|')).toMatchObject({ kind: 'path', prefix: '_se', segments: ['logs'], index: 'logs' })
    expect(at('GET _cat/in|')).toMatchObject({ kind: 'path', prefix: 'in', segments: ['_cat'], index: '' })
    expect(at('GET logs/_search?si|').kind).toBe('none')
  })
  it('请求体里的键与值', () => {
    expect(at('GET logs/_search\n{\n  "qu|')).toMatchObject({ kind: 'key', prefix: 'qu', quoted: true, index: 'logs' })
    expect(at('GET logs/_search\n{\n  "query": {\n    "match": {\n      "|')).toMatchObject({ kind: 'key', prefix: '', quoted: true, key: 'match' })
    expect(at('GET logs/_search\n{\n  "sort": [{"|')).toMatchObject({ kind: 'key', key: 'sort' })
    expect(at('GET logs/_search\n{\n  "aggs": {"a": {"terms": {"field": "le|')).toMatchObject({ kind: 'value', prefix: 'le', key: 'field' })
    expect(at('GET logs/_search\n{ si|')).toMatchObject({ kind: 'key', prefix: 'si', quoted: false })
    expect(at('GET logs/_search\n{"size": 1|').kind).toBe('none')
    expect(at('POST _sql\n{"query": """SELECT |').kind).toBe('none')
  })
  it('JSON 扫描跳过注释', () => {
    expect(scanJSON('{ # x {\n "a": 1, // {\n "b"').depth).toBe(1)
    expect(scanJSON('{"a": "x{"}').depth).toBe(0)
  })
  it('路径候选与字段', () => {
    const schema = { 'logs-1': ['a', 'b'], 'logs-2': ['b', 'c'], other: ['z'] }
    expect(pathOptions({ kind: 'path', from: 0, prefix: '', segments: [] }, schema)).toEqual(expect.arrayContaining(['_search', 'logs-1', 'other']))
    expect(pathOptions({ kind: 'path', from: 0, prefix: '', segments: ['logs-1'] }, schema)).toContain('_mapping')
    expect(pathOptions({ kind: 'path', from: 0, prefix: '', segments: ['_cat'] }, schema)).toContain('indices')
    expect(fieldsFor(schema, 'logs-*')).toEqual(['a', 'b', 'c'])
    expect(fieldsFor(schema, 'logs-1,other')).toEqual(['a', 'b', 'z'])
    expect(fieldsFor(schema, '')).toEqual([])
  })
})

describe('整篇文档的修改', () => {
  it('改动、新增、删除字段', () => {
    const orig = { a: 'x', n: 1, o: { k: [1, 2] }, gone: true }
    const next = { a: 'y', n: 1, o: { k: [1, 2] }, add: null }
    expect(docChanges(orig, next)).toEqual({
      set: { a: 'y', add: null, gone: { $none: true } },
      old: { a: 'x', add: { $none: true }, gone: { $json: true } },
    })
    expect(docChanges(orig, { ...orig })).toBeNull()
    expect(docChanges({ o: { a: 1, b: 2 } }, { o: { b: 2, a: 1 } })).toBeNull()
  })
  it('单元格编码与比较', () => {
    expect(cellOf('s')).toBe('s')
    expect(cellOf(null)).toBeNull()
    expect(cellOf(3)).toEqual({ $json: 3 })
    expect(sameJSON([1, { a: 2 }], [1, { a: 2 }])).toBe(true)
    expect(sameJSON([1], [1, 2])).toBe(false)
  })
  it('行的键', () => {
    expect(rowKey({ _id: '1', _index: 'logs', _routing: { $none: true } }, ['_id', '_index', '_routing'])).toEqual({ _id: '1', _index: 'logs' })
    expect(rowKey({ _id: '1', _index: 'logs', _routing: 'r1' }, ['_id', '_index', '_routing'])).toEqual({ _id: '1', _index: 'logs', _routing: 'r1' })
    expect(rowKey({ _index: 'logs' }, ['_id', '_index'])).toBeNull()
  })
})

describe('结构页的纯函数', () => {
  it('索引名', () => {
    for (const ok of ['logs', 'logs-2026.12', '.hidden', 'a_b']) expect(indexNameOK(ok), ok).toBe(true)
    for (const bad of ['', 'Logs', '_x', '-x', '+x', 'a b', 'a/b', 'a*', 'a,b', 'a#b', 'a:b', '.', '..']) expect(indexNameOK(bad), bad).toBe(false)
  })
  it('设置展开与可改判断', () => {
    expect(flattenSettings({ index: { number_of_replicas: '1', blocks: { write: 'true' }, query: { default_field: ['*'] } } }))
      .toEqual({ 'index.number_of_replicas': '1', 'index.blocks.write': 'true', 'index.query.default_field': '["*"]' })
    expect(flattenSettings({ 'index.refresh_interval': '1s' })).toEqual({ 'index.refresh_interval': '1s' })
    expect(isDynamic('index.number_of_replicas', ['index.number_of_replicas'])).toBe(true)
    expect(isDynamic('index.routing.allocation.require.box', ['index.routing.allocation.*'])).toBe(true)
    expect(isDynamic('index.number_of_shards', ['index.number_of_replicas'])).toBe(false)
    expect(settingValue('["a","b"]', '["*"]')).toEqual(['a', 'b'])
    expect(settingValue('2', '1')).toBe('2')
  })
  it('追加字段', () => {
    expect(buildProperties([{ path: 'isbn', type: 'keyword', params: '' }, { path: 'address.zip', type: 'keyword', params: '{"ignore_above": 32}' }, { path: '', type: '', params: '' }]))
      .toEqual({ properties: { isbn: { type: 'keyword' }, address: { properties: { zip: { type: 'keyword', ignore_above: 32 } } } } })
    expect(buildProperties([{ path: 'a', type: '', params: '' }])).toEqual({ row: 1, reason: 'field' })
    expect(buildProperties([{ path: 'a', type: 'text', params: 'x' }])).toEqual({ row: 1, reason: 'params' })
  })
  it('映射树', () => {
    const tree = mappingTree({ dynamic: 'strict', properties: { title: { type: 'text', fields: { keyword: { type: 'keyword', ignore_above: 256 } } }, addr: { properties: { city: { type: 'keyword' } } } } })
    expect(tree.map((n) => [n.name, n.type])).toEqual([['addr', 'object'], ['title', 'text']])
    expect(tree[0].children[0]).toMatchObject({ name: 'city', path: 'addr.city', type: 'keyword' })
    expect(tree[1].children[0]).toMatchObject({ name: 'keyword', path: 'title.keyword', multi: true, params: { ignore_above: 256 } })
    expect(mappingTree({ mappings: { properties: { a: { type: 'long' } } } })[0].name).toBe('a')
    expect(mappingTree(undefined)).toEqual([])
  })
  it('模板名', () => {
    expect(templateRef('_index_template/logs')).toEqual({ kind: 'index_template', name: 'logs' })
    expect(templateRef('_component_template/base')).toEqual({ kind: 'component_template', name: 'base' })
    expect(templateRef('_template/old')).toEqual({ kind: 'legacy_template', name: 'old' })
    expect(templateRef('logs')).toBeNull()
  })
})

describe('高亮', () => {
  /** 文档按记号分成「类别:原文」 */
  function tokens(doc: string): string[] {
    const state = EditorState.create({ doc, extensions: [esLanguage] })
    const tree = ensureSyntaxTree(state, doc.length, 5000)!
    const out: string[] = []
    tree.iterate({ enter: (n) => { if (n.name !== 'Document' && n.from < n.to) out.push(n.name + ':' + doc.slice(n.from, n.to)) } })
    return out
  }
  it('方法、路径、查询串、JSON、三引号、注释', () => {
    const got = tokens('# 说明\nGET logs-*/_search?size=1\n{\n  "query": {"match": {"msg": "x"}}, "n": 1.5, "b": true, "z": null, // 行尾\n  "s": """\nGET 不是请求\n"""\n}')
    for (const want of ['comment:# 说明', 'keyword:GET', 'typeName:logs-*', 'variableName.function:_search', 'operator:?', 'propertyName:size', 'string:1',
      'propertyName:"query"', 'string:"x"', 'number:1.5', 'bool:true', 'null:null', 'comment:// 行尾', 'string:"""', 'string:GET 不是请求']) expect(got, want).toContain(want)
    expect(got).not.toContain('keyword:GET 不是请求')
  })
})
