import { describe, expect, it } from 'vitest'
import { hasLanguage, languageFor, pickAt, plainLanguage, registerLanguage, registeredLanguages, splitBlocks, splitByLead, splitLines, splitWhole } from '@/drivers'

const texts = (list: { text: string }[]) => list.map((s) => s.text)

describe('语言登记与分派', () => {
  it('六个驱动的语言都已登记', () => {
    for (const l of ['sql:mysql', 'sql:sqlite', 'sql:postgres', 'mongo', 'redis', 'es']) expect(hasLanguage(l), l).toBe(true)
    expect(registeredLanguages()).toEqual(expect.arrayContaining(['sql:mysql', 'sql:sqlite']))
  })

  it('MySQL / SQLite 沿用 lib/sqlsplit 的切分', () => {
    expect(texts(languageFor('sql:mysql').split('SELECT 1; # 注释\nSELECT "a;b";'))).toEqual(['SELECT 1', 'SELECT "a;b"'])
    // SQLite 的触发器体里的分号不切
    const trg = 'CREATE TRIGGER t AFTER INSERT ON a BEGIN SELECT 1; SELECT 2; END; SELECT 3'
    expect(texts(languageFor('sql:sqlite').split(trg))).toEqual(['CREATE TRIGGER t AFTER INSERT ON a BEGIN SELECT 1; SELECT 2; END', 'SELECT 3'])
    expect(languageFor('sql:mysql').statementAt('SELECT 1;\nSELECT 2;', 12)?.text).toBe('SELECT 2')
  })

  it('SQL 语言有格式化，占位语言没有', async () => {
    const mysql = languageFor('sql:mysql')
    expect(mysql.sql).toBe(true)
    expect(await mysql.format!('select a from t where b = 1')).toMatch(/^SELECT\s+a\s+FROM\s+t\s+WHERE\s+b = 1$/)
    for (const l of ['redis']) expect(languageFor(l).format, l).toBeUndefined()
    expect(languageFor('mongo').sql).toBeFalsy()
    const pg = languageFor('sql:postgres')
    expect(pg.sql).toBe(true)
    expect(await pg.format!('select a from "T" where b = 1')).toMatch(/^SELECT\s+a\s+FROM\s+"T"\s+WHERE\s+b = 1$/)
  })

  it('PostgreSQL 按服务端的规则切分（美元引号、E 字符串、嵌套注释）', () => {
    const pg = languageFor('sql:postgres')
    expect(texts(pg.split("SELECT $f$a;b$f$; SELECT E'x\\';y'; /* a /* b; */ c; */ SELECT 3"))).toEqual(["SELECT $f$a;b$f$", "SELECT E'x\\';y'", 'SELECT 3'])
    expect(pg.browseTemplate!('Users', 'id > 1')).toBe('SELECT * FROM "Users" WHERE id > 1 LIMIT 100;')
  })

  it('语言扩展可以带结构快照', () => {
    expect(() => languageFor('sql:mysql').extension({ users: ['id', 'name'] })).not.toThrow()
    expect(() => languageFor('redis').extension({ 'user:1': ['name'] })).not.toThrow()
  })

  it('没登记的语言按纯文本处理', () => {
    const l = languageFor('memdoc')
    expect(l).toBe(plainLanguage)
    expect(texts(l.split('  find users {}\n\ncount users {}  '))).toEqual(['find users {}\n\ncount users {}'])
    expect(languageFor(undefined)).toBe(plainLanguage)
  })

  it('后登记的覆盖先登记的', () => {
    registerLanguage('test-lang', { extension: () => [], split: splitWhole, statementAt: () => undefined })
    registerLanguage('test-lang', { extension: () => [], split: (t) => splitLines(t), statementAt: () => undefined, example: 'x' })
    expect(languageFor('test-lang').example).toBe('x')
    expect(texts(languageFor('test-lang').split('a\nb'))).toEqual(['a', 'b'])
  })
})

describe('通用切分', () => {
  it('按行：跳过空行与注释，反斜杠续行，偏移可还原', () => {
    const src = '# 注释\nGET a\n\n  SET b "x y" \\\n  EX 10\nDEL c'
    const list = splitLines(src, { comments: ['#'], continuation: true })
    expect(texts(list)).toEqual(['GET a', 'SET b "x y" \\\n  EX 10', 'DEL c'])
    for (const s of list) expect(src.slice(s.start, s.end)).toBe(s.text)
    expect(list.map((s) => s.startLine)).toEqual([2, 4, 6])
    expect(texts(languageFor('redis').split(src))).toEqual(texts(list))
  })

  it('按空行分段', () => {
    const src = 'db.a.find({\n  x: 1\n})\n\n// 注释\ndb.b.count()\r\n\r\n'
    const list = splitBlocks(src, ['//'])
    expect(texts(list)).toEqual(['db.a.find({\n  x: 1\n})', 'db.b.count()'])
    for (const s of list) expect(src.slice(s.start, s.end)).toBe(s.text)
  })

  it('ES：方法行开始一条请求，JSON 体跟着它', () => {
    const src = '# 查索引\nGET _cat/indices?v\n\nPOST logs/_search\n{\n  "query": {"match_all": {}}\n}\n\nDELETE old'
    expect(texts(languageFor('es').split(src))).toEqual(['GET _cat/indices?v', 'POST logs/_search\n{\n  "query": {"match_all": {}}\n}', 'DELETE old'])
    expect(texts(splitByLead('x\ny\nGET a', (l) => l.startsWith('GET')))).toEqual(['x\ny', 'GET a'])
  })

  it('整段', () => {
    expect(splitWhole('   ')).toEqual([])
    expect(splitWhole('\n a \n b \n')[0]).toMatchObject({ text: 'a \n b', startLine: 2 })
  })

  it('光标所在语句', () => {
    const src = 'GET a\nGET b\n\nGET c'
    const list = splitLines(src)
    expect(pickAt(list, src, 2)?.text).toBe('GET a')
    expect(pickAt(list, src, 5)?.text).toBe('GET a')
    expect(pickAt(list, src, 6)?.text).toBe('GET b')
    expect(pickAt(list, src, 13)?.text).toBe('GET c')
    expect(pickAt([], src, 0)).toBeUndefined()
    expect(languageFor('es').statementAt('GET a\n\nPOST b\n{"x": 1}', 12)?.text).toBe('POST b\n{"x": 1}')
  })
})
