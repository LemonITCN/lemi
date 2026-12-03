import { describe, expect, it } from 'vitest'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { EditorState } from '@codemirror/state'
import { CompletionContext, type CompletionResult } from '@codemirror/autocomplete'
import { driverUI, languageFor } from '@/drivers'
import { actionParams } from '@/lib/nav'
import { splitMongo, statementAt } from './split'
import { formatMongo, formatStatement, tokenize } from './format'
import { collectionInContext, mongoCompletion } from './lang'
import { JSONSyntaxError, parseOrdered, printOrdered, topField } from './ordered'
import { collRef } from './index'
import { mongoActionFields, nodeMenu, rowMenu } from './ui'
import { dangerOf } from './danger'
import { i18n } from '@/i18n'

const tr = (k: string) => i18n.global.t(k) as string

const casesPath = fileURLToPath(new URL('../../../../lemi-service/internal/driver/mongodb/mshell/testdata/split_cases.json', import.meta.url))
const cases: { name: string; input: string; statements: string[]; startLines?: number[] }[] = JSON.parse(readFileSync(casesPath, 'utf8'))

describe('与服务端共用的切分用例（mshell/testdata/split_cases.json）', () => {
  for (const c of cases) {
    it(c.name, () => {
      const got = splitMongo(c.input)
      expect(got.map((s) => s.text)).toEqual(c.statements)
      for (const s of got) expect(c.input.slice(s.start, s.end)).toBe(s.text)
      if (c.startLines) expect(got.map((s) => s.startLine)).toEqual(c.startLines)
    })
  }
  it('通过语言登记取到的是同一套规则', () => {
    const l = languageFor('mongo')
    expect(l.split('db.a.find()\n  .limit(1)\ndb.b.find()').map((s) => s.text)).toEqual(['db.a.find()\n  .limit(1)', 'db.b.find()'])
    expect(l.sql).toBeFalsy()
    expect(l.docView).toBe('json')
  })
})

describe('光标所在语句', () => {
  const src = 'db.a.find({\n  x: 1\n})\n\ndb.b.count()'
  it('多行对象内', () => expect(statementAt(src, 14)?.text).toBe('db.a.find({\n  x: 1\n})'))
  it('第二条', () => expect(statementAt(src, src.length)?.text).toBe('db.b.count()'))
  it('两条之间换行后取下一条', () => expect(statementAt('db.a.find()\n', 12)).toBeDefined())
})

// 格式化只改空白：去掉空白后的记号序列不变（末尾多余的逗号除外）
function toks(s: string): string[] {
  const list = tokenize(s)!.map((x) => x.s)
  return list.filter((x, i) => !(x === ',' && [')', ']', '}'].includes(list[i + 1])))
}

describe('格式化', () => {
  it('短语句写成一行，统一空格', () => {
    expect(formatMongo('db.users.find({age:{$gt:18}},{name:1,_id:0}).sort({age:-1}).limit(10)'))
      .toBe('db.users.find({ age: { $gt: 18 } }, { name: 1, _id: 0 })\n  .sort({ age: -1 })\n  .limit(10)')
    expect(formatMongo('db.users.find({age:{$gt:18}}).sort({age:-1}).limit(10)')).toBe('db.users.find({ age: { $gt: 18 } }).sort({ age: -1 }).limit(10)')
    expect(formatMongo('db.a.insertOne({ x : [ 1 ,2 ] , y : "a  b" })')).toBe('db.a.insertOne({ x: [1, 2], y: "a  b" })')
  })

  it('长对象逐项换行，长方法链在点号前换行', () => {
    const src = 'db.orders.aggregate([{$match:{status:"paid",amount:{$gte:100}}},{$group:{_id:"$customer",total:{$sum:"$amount"},n:{$sum:1}}},{$sort:{total:-1}}])'
    const out = formatMongo(src)
    expect(out).toBe([
      'db.orders.aggregate([',
      '  { $match: { status: "paid", amount: { $gte: 100 } } },',
      '  { $group: { _id: "$customer", total: { $sum: "$amount" }, n: { $sum: 1 } } },',
      '  { $sort: { total: -1 } }',
      '])',
    ].join('\n'))
    const chain = formatMongo('db.events.find({ type: "click", "meta.page": "/home" }).sort({ at: -1 }).skip(100).limit(50).projection({ at: 1 })')
    expect(chain).toBe('db.events.find({ type: "click", "meta.page": "/home" })\n  .sort({ at: -1 })\n  .skip(100)\n  .limit(50)\n  .projection({ at: 1 })')
  })

  it('只改空白、格式化两次结果相同、语句数不变', () => {
    const corpus = [
      'db.a.find({n: /a;b\\/c/i, d: 10 / 2, e: -1, f: !true})',
      "db.getCollection('x y').updateMany({ $or: [{ a: { $exists: false } }, { b: null }] }, { $set: { c: NumberLong('9007199254740993'), d: ISODate('2026-01-02T03:04:05Z') }, $inc: { n: 1 } }, { upsert: true })",
      'db.a.find({ s: `模板\n跨行` , "中文字段": "值" })',
      'db.a.find({},{_id:0,});db.b.count()\ndb.c.distinct("x")',
      'db.a.bulkWrite([{ insertOne: { document: { x: 1 } } }, { updateOne: { filter: { x: 1 }, update: { $set: { y: 2 } } } }, { deleteOne: { filter: { z: 3 } } }])',
      'BEGIN\ndb.a.insertOne({x:1})\nCOMMIT',
      'db.a.find({ a: 1e-5, b: 0x1F, c: .5, d: 1.5e+10 })',
    ]
    for (const src of corpus) {
      const out = formatMongo(src)
      expect(formatMongo(out), src).toBe(out)
      expect(splitMongo(out).length, src).toBe(splitMongo(src).length)
      const a = splitMongo(src).map((s) => toks(s.text))
      const b = splitMongo(out).map((s) => toks(s.text))
      expect(b, src).toEqual(a)
    }
  })

  it('有注释、use / show、括号不配对时原样保留，语句之间的原文不动', () => {
    expect(formatStatement('db.a.find({ x: 1 /* 注释 */ })')).toBe('db.a.find({ x: 1 /* 注释 */ })')
    expect(formatStatement('use my-db')).toBe('use my-db')
    expect(formatStatement('show  collections')).toBe('show  collections')
    expect(formatStatement('db.a.find({')).toBe('db.a.find({')
    expect(formatMongo('// 查询\ndb.a.find({x:1})\n\n\n/* 下一条 */ db.b.find()')).toBe('// 查询\ndb.a.find({ x: 1 })\n\n\n/* 下一条 */ db.b.find()')
    expect(formatStatement('db.a.find({ a: [1, , 2] })')).toBe('db.a.find({ a: [1, , 2] })')
  })
})

describe('补全', () => {
  const schema = { users: ['_id', 'name', 'age', 'address.city'], 'order items': ['sku'] }
  const src = mongoCompletion(schema)
  const complete = (doc: string, explicit = false): CompletionResult | null => {
    const state = EditorState.create({ doc })
    return src(new CompletionContext(state, doc.length, explicit)) as CompletionResult | null
  }
  const labels = (r: CompletionResult | null) => (r?.options || []).map((o) => o.label)

  it('db. 后面是集合与库方法；名字不是标识符的集合用 getCollection', () => {
    const r = complete('db.')
    expect(labels(r)).toEqual(expect.arrayContaining(['users', 'order items', 'getCollection', 'dropDatabase']))
    expect(r!.options.find((o) => o.label === 'order items')!.apply).toBe('getCollection("order items")')
    expect(labels(r)).not.toContain('eval')
  })

  it('集合后面是集合方法，调用后面是游标方法', () => {
    expect(labels(complete('db.users.'))).toEqual(expect.arrayContaining(['find', 'aggregate', 'insertOne', 'createIndex']))
    expect(labels(complete('db.users.'))).not.toContain('mapReduce')
    expect(labels(complete('db.getCollection("order items").f'))).toContain('find')
    expect(labels(complete('db.users.find({}).'))).toEqual(expect.arrayContaining(['sort', 'limit', 'skip', 'toArray']))
    expect(labels(complete('rs.'))).toContain('status')
  })

  it('对象里补当前集合的字段名与操作符；"$ 引用补字段', () => {
    const r = complete('db.users.find({ na')
    expect(labels(r)).toEqual(expect.arrayContaining(['name', 'age', '$and']))
    expect(r!.options.find((o) => o.label === 'address.city')!.apply).toBe('"address.city"')
    expect(labels(complete('db.users.find({ age: { $g'))).toEqual(expect.arrayContaining(['$gt', '$gte']))
    expect(labels(complete('db.users.aggregate([{ $group: { _id: "$'))).toEqual(expect.arrayContaining(['$name', '$age']))
    expect(complete('db.users.find({ name: "ab')).toBeNull()
  })

  it('语句开头补 db、use 与构造器', () => {
    expect(labels(complete('d', true))).toEqual(expect.arrayContaining(['db', 'use', 'ObjectId', 'ISODate']))
  })

  it('找出语句里的集合', () => {
    expect(collectionInContext('db.users.find({')).toBe('users')
    expect(collectionInContext('db.getCollection("a b").find({')).toBe('a b')
    expect(collectionInContext('db["x"].find({')).toBe('x')
    expect(collectionInContext('db.a.find(); db.b.find({')).toBe('b')
    expect(collectionInContext('db.getSiblingDB("x").stats(')).toBeUndefined()
  })

  it('语言扩展带结构快照不报错', () => {
    expect(() => languageFor('mongo').extension(schema)).not.toThrow()
  })
})

describe('保序 JSON', () => {
  it('字段顺序（含像整数的字段名）与数字原文不变', () => {
    const src = '{"b": 1, "2023": {"$numberLong": "9007199254740993"}, "a": [1.50, -0, 1e3], "s": "\\u4e2d\\"", "n": null}'
    const node = parseOrdered(src)
    expect(printOrdered(node, '')).toBe('{"b":1,"2023":{"$numberLong":"9007199254740993"},"a":[1.50,-0,1e3],"s":"\\u4e2d\\"","n":null}')
    expect(printOrdered(node)).toBe('{\n  "b": 1,\n  "2023": {\n    "$numberLong": "9007199254740993"\n  },\n  "a": [1.50, -0, 1e3],\n  "s": "\\u4e2d\\"",\n  "n": null\n}')
    expect(printOrdered(parseOrdered(printOrdered(node)), '')).toBe(printOrdered(node, ''))
    expect(topField(node, '2023')).toEqual({ t: 'o', e: [['"$numberLong"', '$numberLong', { t: 's', raw: '"9007199254740993"' }]] })
  })

  it('不合法时给出行列', () => {
    try {
      parseOrdered('{\n  "a": 1,\n  b: 2\n}')
      expect.unreachable()
    } catch (e) {
      expect(e).toBeInstanceOf(JSONSyntaxError)
      expect((e as JSONSyntaxError).line).toBe(3)
      expect((e as JSONSyntaxError).col).toBe(3)
    }
    expect(() => parseOrdered('{"a": 1} x')).toThrow(JSONSyntaxError)
    expect(() => parseOrdered('{"a": 01}')).toThrow(JSONSyntaxError)
    expect(() => parseOrdered('{"a": ObjectId("x")}')).toThrow(JSONSyntaxError)
  })
})

describe('驱动登记', () => {
  it('表格页「在控制台打开」与集合写法', () => {
    expect(languageFor('mongo').browseTemplate!('users', '{ age: { $gt: 18 } }')).toBe('db.users.find({ age: { $gt: 18 } })')
    expect(languageFor('mongo').browseTemplate!('order items', '')).toBe('db.getCollection("order items").find({})')
    expect(collRef('stats')).toBe('db.getCollection("stats")')
    expect(collRef('$x')).toBe('db.$x')
  })

  it('驱动界面：结构页、行菜单、集合菜单、管理动作参数', () => {
    const ui = driverUI('mongodb')!
    expect(typeof ui.structure).toBe('function')
    expect(ui.rowMenu).toBe(rowMenu)
    expect(ui.actionFields).toBe(mongoActionFields)
    const conn = { id: 'c1', name: 'm', driver: 'mongodb' } as any
    const row = { _id: { $ext: 'ObjectId', v: '000000000000000000000001' }, name: 'a' }
    const base = { conn, db: 'app', table: 'users', row, keyCols: ['_id'], reload: () => {} }
    expect(rowMenu({ ...base, editable: true }).map((m) => m.label)).toEqual([tr('mongodb.doc.edit'), tr('mongodb.doc.copy')])
    expect(rowMenu({ ...base, editable: false }).map((m) => m.label)).toEqual([tr('mongodb.doc.view')])
    expect(rowMenu({ ...base, table: '', editable: true })).toEqual([])
    expect(rowMenu({ ...base, row: { _id: { $none: true } } as any, editable: true })).toEqual([])
    const coll = { key: 'k', path: ['app', 'collections', 'users'], kind: 'collection', name: 'users', icon: '', expandable: false, actions: [], ref: { db: 'app', table: 'users' } }
    const nctx = { conn, node: coll, canWrite: true, canManage: false, refresh: () => {} }
    expect(nodeMenu(nctx).map((m) => m.label)).toEqual([tr('mongodb.doc.insert')])
    expect(nodeMenu({ ...nctx, canWrite: false })).toEqual([])
    expect(nodeMenu({ ...nctx, node: { ...coll, kind: 'view' } })).toEqual([])
    const node = { key: 'k', path: ['app'], kind: 'database', name: 'app', icon: '', expandable: true, actions: [], ref: { db: 'app' } }
    const fields = mongoActionFields('create_database', node)!
    expect(fields.map((f) => f.key)).toEqual(['name', 'collection'])
    // 新建索引的键按 JSON 原文传：复合索引的键顺序不丢
    const ix = mongoActionFields('new_index', node)!
    expect(actionParams(ix, { body: '{"b": 1, "a": -1}', name: '' })).toEqual({ body: '{"b": 1, "a": -1}' })
    expect(() => actionParams(ix, { body: '{bad', name: '' })).toThrow('body')
    expect(mongoActionFields('drop', node)).toBeUndefined()
  })
})

describe('执行前要确认的语句', () => {
  it('删库、删集合、删索引、无条件批量删改等要确认', () => {
    const cases: [string, string][] = [
      ['db.dropDatabase()', 'dropDatabase'],
      ['db.getSiblingDB("x").dropDatabase()', 'dropDatabase'],
      ['db.users.drop()', 'drop'],
      ['db.getCollection("a b").drop()', 'drop'],
      ['db.users.dropIndex("age_1")', 'dropIndex'],
      ['db.users.dropIndexes()', 'dropIndex'],
      ['db.users.deleteMany({})', 'deleteAll'],
      ['db.users.deleteMany()', 'deleteAll'],
      ['db.users.remove({ })', 'deleteAll'],
      ['db.users.updateMany({}, { $set: { a: 1 } })', 'updateAll'],
      ['db.dropUser("u")', 'dropUser'],
      ['db.dropAllRoles()', 'dropRole'],
      ['db.killOp(123)', 'killOp'],
      ['rs.stepDown(60)', 'stepDown'],
      ['db.fsyncLock()', 'fsyncLock'],
      ['db.a.renameCollection("b", true)', 'renameDrop'],
      ['db.runCommand({ dropDatabase: 1 })', 'dropDatabase'],
      ['db.adminCommand({ "replSetStepDown": 60 })', 'stepDown'],
      ['db.runCommand({ drop: "users" })', 'drop'],
    ]
    for (const [stmt, want] of cases) expect(dangerOf(stmt), stmt).toBe(want)
    expect(languageFor('mongo').danger!('db.dropDatabase()')).toBe(tr('mongodb.danger.dropDatabase'))
  })

  it('普通读写、带条件的删改、字符串与注释里的字样不算', () => {
    for (const stmt of ['db.users.find({ drop: 1 })', 'db.users.deleteMany({ age: { $lt: 18 } })', 'db.users.updateMany({ a: 1 }, { $set: { b: 2 } })',
      'db.users.insertOne({ s: "db.dropDatabase()" })', 'db.users.find() // db.users.drop()', 'db.a.renameCollection("b")', 'db.runCommand({ ping: 1 })',
      'db.users.aggregate([{ $match: {} }])', 'show dbs']) {
      expect(dangerOf(stmt), stmt).toBe('')
    }
  })
})
