import { describe, expect, it } from 'vitest'
import { buildChanges, cellKind, copyAs, displayText, docFilterFor, mergeFilter, parseTSV, plainText, searchFilterFor, toTSV } from './model'

describe('文档单元格（$json / $ext / $none）', () => {
  const oid = { $ext: 'ObjectId', v: '65a1b2c3d4e5f60718293a4b' }
  it('显示文本', () => {
    expect(displayText({ $json: { city: '上海', tags: ['a'] } })).toBe('{"city":"上海","tags":["a"]}')
    expect(displayText({ $json: 'x'.repeat(400) }).length).toBe(301)
    expect(displayText(oid)).toBe('ObjectId("65a1b2c3d4e5f60718293a4b")')
    expect(displayText({ $ext: 'Int64', v: '9007199254740993' })).toBe('9007199254740993')
    expect(displayText({ $ext: 'Date', v: '2024-05-01T08:00:00Z' })).toBe('Date("2024-05-01T08:00:00Z")')
    expect(displayText({ $none: true })).toBe('')
    expect(displayText(null)).toBe('NULL')
  })
  it('复制文本：没有的字段为空，与 NULL 的写法分开', () => {
    expect(plainText({ $json: [1, 2] })).toBe('[1,2]')
    expect(plainText({ $none: true }, 'NULL')).toBe('')
    expect(plainText(null, 'NULL')).toBe('NULL')
    expect(plainText({ $ext: 'Double', v: '1.5' })).toBe('1.5')
  })
  it('显示类别', () => {
    expect(cellKind(null)).toBe('null')
    expect(cellKind({ $none: true })).toBe('none')
    expect(cellKind({ $json: 3 })).toBe('num')
    expect(cellKind({ $ext: 'Int32', v: '3' })).toBe('num')
    expect(cellKind(oid)).toBe('special')
    expect(cellKind({ $json: { a: 1 } })).toBe('special')
    expect(cellKind({ $bin: 'AA==', len: 1 })).toBe('special')
    expect(cellKind('x')).toBe('')
  })
  it('复制为 CSV / JSON / Markdown', () => {
    const cols = [{ name: '_id', type: '', kind: 'objectid' }, { name: 'address', type: '', kind: 'other' }, { name: 'age', type: '', kind: 'other' }]
    const rows = [[oid, { $json: { city: '上海' } }, { $none: true }]]
    expect(copyAs('csv', cols as any, rows as any, { dialect: 'mysql', docMode: true })).toBe('_id,address,age\n"ObjectId(""65a1b2c3d4e5f60718293a4b"")","{""city"":""上海""}",')
    expect(JSON.parse(copyAs('json', cols as any, rows as any, { dialect: 'mysql', docMode: true }))).toEqual([{ _id: { $oid: '65a1b2c3d4e5f60718293a4b' }, address: { city: '上海' } }])
    expect(copyAs('markdown', cols as any, rows as any, { dialect: 'mysql', docMode: true })).toContain('| ObjectId("65a1b2c3d4e5f60718293a4b") | {"city":"上海"} |  |')
  })
  it('变更集：$none 删字段、新行不写没有的字段、键带原编码', () => {
    const cols = [{ name: '_id', type: '', kind: 'objectid', pk: true }, { name: 'name', type: '', kind: 'other' }, { name: 'tags', type: '', kind: 'other' }]
    const orig = [[oid, 'alice', { $json: ['a'] }]]
    const edits = new Map([[0, new Map<number, any>([[1, 'alice2'], [2, { $none: true }]])]])
    const added = [[{ $none: true }, 'bob', { $json: ['x'] }]]
    expect(buildChanges(orig as any, edits as any, added as any, new Set([0]) as any, cols as any, ['_id'], { docMode: true })).toEqual([
      { op: 'insert', values: { name: 'bob', tags: { $json: ['x'] } } },
      { op: 'delete', key: { _id: oid } },
    ])
    expect(buildChanges(orig as any, edits as any, [], new Set(), cols as any, ['_id'], { docMode: true })).toEqual([
      { op: 'update', key: { _id: oid }, set: { name: 'alice2', tags: { $none: true } }, old: { name: 'alice', tags: { $json: ['a'] } } },
    ])
    // 关系库：没有 origin / table 标注的列不写（计算列等）
    expect(buildChanges(orig as any, edits as any, [], new Set(), cols as any, ['_id'])).toEqual([])
  })
})

describe('按此值筛选与合并条件', () => {
  const col = { name: 'age', type: '', kind: 'other' }
  it('文档库', () => {
    expect(docFilterFor(col as any, { $json: 30 })).toBe('{"age":30}')
    expect(docFilterFor({ name: '_id', type: '', kind: '' } as any, { $ext: 'ObjectId', v: 'ab' })).toBe('{"_id":{"$oid":"ab"}}')
    expect(docFilterFor(col as any, { $none: true })).toBe('{"age":{"$exists":false}}')
    expect(docFilterFor(col as any, null)).toBe('{"age":null}')
    expect(mergeFilter('document', '', '{"age":30}')).toBe('{"age":30}')
    expect(mergeFilter('document', '{"name": "bob"}', '{"age":30}')).toBe('{"name":"bob","age":30}')
    expect(mergeFilter('document', '{"age": {"$gt": 1}}', '{"age":30}')).toBe('{"$and":[{"age":{"$gt":1}},{"age":30}]}')
    expect(mergeFilter('document', '{bad', '{"age":30}')).toBe('{"age":30}')
  })
  it('搜索库', () => {
    expect(searchFilterFor({ name: 'user.name', type: '', kind: '' } as any, 'a "b"')).toBe('user.name:"a \\"b\\""')
    expect(searchFilterFor({ name: 'my field', type: '', kind: '' } as any, null)).toBe('!_exists_:my\\ field')
    expect(mergeFilter('search', 'status:paid', 'age:"3"')).toBe('(status:paid) AND age:"3"')
    expect(JSON.parse(mergeFilter('search', '{"query": {"match_all": {}}}', 'age:"3"'))).toEqual({ query: { bool: { filter: [{ match_all: {} }, { query_string: { query: 'age:"3"' } }] } } })
    expect(JSON.parse(mergeFilter('search', '{"term": {"a": 1}}', 'age:"3"'))).toEqual({ bool: { filter: [{ term: { a: 1 } }, { query_string: { query: 'age:"3"' } }] } })
  })
  it('关系库照旧用 AND', () => {
    expect(mergeFilter('relational', "status = 'paid'", '`age` = 3')).toBe("(status = 'paid') AND `age` = 3")
    expect(mergeFilter('relational', '  ', '`age` = 3')).toBe('`age` = 3')
  })
})

describe('TSV', () => {
  it('Excel 风格的多行单元格与引号', () => {
    expect(parseTSV('a\tb\r\n"多行\n内容"\t"有""引号"""\r\n')).toEqual([['a', 'b'], ['多行\n内容', '有"引号"']])
  })
  it('往返', () => {
    const rows = [['x\ty', 'line1\nline2', 'q"'], ['', 'plain', '1']]
    expect(parseTSV(toTSV(rows))).toEqual(rows)
  })
  it('单个值', () => expect(parseTSV('hello')).toEqual([['hello']]))
})

describe('变更集', () => {
  const cols = [{ name: 'id', type: 'INT', kind: 'int', origin: 'id', table: 't', pk: true }, { name: 'n', type: 'TEXT', kind: 'text', origin: 'name', table: 't' }]
  it('改、增、删', () => {
    const orig = [['1', 'a'], ['2', 'b']]
    const edits = new Map([[0, new Map([[1, 'A']])]])
    const ch = buildChanges(orig as any, edits as any, [[{ $default: true }, 'new']] as any, new Set([1]), cols as any, ['id'])
    expect(ch).toEqual([
      { op: 'update', key: { id: '1' }, set: { name: 'A' }, old: { name: 'a' } },
      { op: 'insert', values: { name: 'new' } },
      { op: 'delete', key: { id: '2' } },
    ])
  })
})

describe('复制为', () => {
  const cols = [{ name: 'id', type: 'INT', kind: 'int' }, { name: 's', type: 'VARCHAR', kind: 'string' }]
  it('INSERT', () => expect(copyAs('insert', cols as any, [['1', "it's"], ['2', null]], { dialect: 'mysql', table: 't' }))
    .toBe("INSERT INTO `t` (`id`, `s`) VALUES (1, 'it''s');\nINSERT INTO `t` (`id`, `s`) VALUES (2, NULL);"))
  it('UPDATE 的数值键不加引号', () => expect(copyAs('update', cols as any, [['1', 'a']], { dialect: 'mysql', table: 't', keyCols: ['id'], keyRows: [['7']], keyKinds: ['int'] }))
    .toBe("UPDATE `t` SET `id` = 1, `s` = 'a' WHERE `id` = 7;"))
  it('WHERE', () => expect(copyAs('where', cols as any, [['1', null]], { dialect: 'sqlite' })).toBe('("id" = 1 AND "s" IS NULL)'))
})
