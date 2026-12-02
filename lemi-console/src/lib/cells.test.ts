import { describe, expect, it } from 'vitest'
import { cellsToDoc, compactJSON, extJSON, extLabel, extText, isExtCell, isISODate, isJsonCell, isNoneCell, isNumericCell, plainJSON, rowsToDocs, validateExt } from './cells'

describe('判断', () => {
  it('三种扩展编码', () => {
    expect(isJsonCell({ $json: { a: 1 } })).toBe(true)
    expect(isJsonCell({ $json: null })).toBe(true)
    expect(isExtCell({ $ext: 'ObjectId', v: 'abc' })).toBe(true)
    expect(isNoneCell({ $none: true })).toBe(true)
    for (const v of [null, 'x', { $bin: 'AA==', len: 1 }, { $trunc: 'a', len: 9 }, [1]]) {
      expect(isJsonCell(v) || isExtCell(v) || isNoneCell(v), JSON.stringify(v)).toBe(false)
    }
    expect(isNumericCell({ $json: 30 })).toBe(true)
    expect(isNumericCell({ $ext: 'Int64', v: '9007199254740993' })).toBe(true)
    expect(isNumericCell({ $ext: 'Date', v: '2024-01-01T00:00:00Z' })).toBe(false)
    expect(isNumericCell({ $json: { a: 1 } })).toBe(false)
  })
})

describe('显示文本', () => {
  it('特殊类型写成 类型("文本")，数值类只显示数字', () => {
    expect(extText('ObjectId', '65a1b2c3d4e5f60718293a4b')).toBe('ObjectId("65a1b2c3d4e5f60718293a4b")')
    expect(extText('Date', '2024-05-01T08:00:00Z')).toBe('Date("2024-05-01T08:00:00Z")')
    expect(extText('Int32', '42')).toBe('42')
    expect(extText('Decimal128', '1.50')).toBe('1.50')
    expect(extText('MinKey', '')).toBe('MinKey()')
    expect(extText('Code', 'say "hi"')).toBe('Code("say \\"hi\\"")')
  })
  it('紧凑 JSON 与截断', () => {
    expect(compactJSON({ a: [1, 'x'], b: null })).toBe('{"a":[1,"x"],"b":null}')
    expect(compactJSON({ s: 'abcdefghij' }, 8)).toBe('{"s":"ab…')
    expect(compactJSON(undefined)).toBe('undefined')
  })
})

describe('还原成 Extended JSON', () => {
  it('特殊类型的对象形式', () => {
    expect(extJSON('ObjectId', 'ab')).toEqual({ $oid: 'ab' })
    expect(extJSON('Date', '2024-01-01T00:00:00Z')).toEqual({ $date: '2024-01-01T00:00:00Z' })
    expect(extJSON('Int64', '5')).toEqual({ $numberLong: '5' })
    expect(extJSON('MaxKey', '')).toEqual({ $maxKey: 1 })
    // Timestamp 等的 v 本身就是 Extended JSON 文本
    expect(extJSON('Timestamp', '{"$timestamp":{"t":1,"i":2}}')).toEqual({ $timestamp: { t: 1, i: 2 } })
    expect(extJSON('Regex', 'not json')).toEqual({ $regex: 'not json' })
  })
  it('单元格还原，$none 省略', () => {
    expect(plainJSON(null)).toEqual({ ok: true, value: null })
    expect(plainJSON('x')).toEqual({ ok: true, value: 'x' })
    expect(plainJSON({ $json: [1, 2] })).toEqual({ ok: true, value: [1, 2] })
    expect(plainJSON({ $ext: 'ObjectId', v: 'ab' })).toEqual({ ok: true, value: { $oid: 'ab' } })
    expect(plainJSON({ $none: true })).toEqual({ ok: false })
    expect(plainJSON({ $trunc: '{"a":', len: 100 })).toEqual({ ok: true, value: '{"a":' })
    expect(plainJSON({ $bin: 'AAE=', len: 2 })).toEqual({ ok: true, value: { $binary: { base64: 'AAE=', subType: '00' } } })
  })
  it('结果行按列名还原成文档数组', () => {
    const cols = [{ name: '_id' }, { name: 'name' }, { name: 'address' }, { name: 'age' }]
    const rows = [
      [{ $ext: 'ObjectId', v: '01' }, 'alice', { $json: { city: '上海' } }, { $json: 30 }],
      [{ $ext: 'ObjectId', v: '02' }, null, { $none: true }, { $ext: 'Int32', v: '17' }],
    ]
    expect(rowsToDocs(cols, rows)).toEqual([
      { _id: { $oid: '01' }, name: 'alice', address: { city: '上海' }, age: 30 },
      { _id: { $oid: '02' }, name: null, age: { $numberInt: '17' } },
    ])
    expect(Object.keys(rowsToDocs(cols, rows)[1])).toEqual(['_id', 'name', 'age'])
  })
  it('整篇文档（顶层值按单元格编码）', () => {
    expect(cellsToDoc({ name: 'carol', vip: { $json: true }, gone: { $none: true }, _id: { $ext: 'ObjectId', v: '03' } }))
      .toEqual({ name: 'carol', vip: true, _id: { $oid: '03' } })
    expect(cellsToDoc({ $json: [1] })).toEqual([1])
  })
  it('树视图里 Extended JSON 单键对象的简写', () => {
    expect(extLabel({ $oid: 'ab' })).toBe('ObjectId("ab")')
    expect(extLabel({ $numberLong: '7' })).toBe('7')
    expect(extLabel({ $date: '2024-01-01T00:00:00Z' })).toBe('Date("2024-01-01T00:00:00Z")')
    expect(extLabel({ $date: { $numberLong: '1' } })).toBeUndefined()
    expect(extLabel({ $oid: 'a', x: 1 })).toBeUndefined()
    expect(extLabel({ city: 'x' })).toBeUndefined()
  })
})

describe('编辑校验', () => {
  it('ISO 时间', () => {
    for (const s of ['2024-05-01', '2024-05-01T08:00:00Z', '2024-05-01T08:00:00.123+08:00', '2024-05-01 08:00']) expect(isISODate(s), s).toBe(true)
    for (const s of ['2024/05/01', 'yesterday', '2024-13-40T00:00:00Z', '']) expect(isISODate(s), s).toBe(false)
  })
  it('按类型校验', () => {
    expect(validateExt('Date', '2024-05-01T08:00:00Z')).toBe('')
    expect(validateExt('Date', 'x')).toBe('date')
    expect(validateExt('Int32', '2147483647')).toBe('')
    expect(validateExt('Int32', '2147483648')).toBe('int')
    expect(validateExt('Int64', '-9223372036854775808')).toBe('')
    expect(validateExt('Int64', '1.5')).toBe('int')
    expect(validateExt('Double', '1e-3')).toBe('')
    expect(validateExt('Double', 'abc')).toBe('number')
    expect(validateExt('ObjectId', '65a1b2c3d4e5f60718293a4b')).toBe('')
    expect(validateExt('ObjectId', '65a1')).toBe('objectId')
    expect(validateExt('UUID', '123e4567-e89b-12d3-a456-426614174000')).toBe('')
    expect(validateExt('Timestamp', 'anything')).toBe('')
  })
})
