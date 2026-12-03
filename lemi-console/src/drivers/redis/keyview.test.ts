import { describe, expect, it } from 'vitest'
import { bytesToCell, cellBytes, decodeUtf8, fullLength, hexText, imageMime, isPartial, keyKind, looksLikeJSON, newKeyValue, parseHexText, prepareChanges, readCommand, shortDuration } from './keyview'
import type { ResultColumn } from '@/lib/meta'

describe('类型与查看命令', () => {
  it('TYPE 归类', () => {
    expect(keyKind('hash')).toBe('hash')
    expect(keyKind('ReJSON-RL')).toBe('json')
    expect(keyKind('TSDB-TYPE')).toBe('other')
    expect(keyKind(undefined)).toBe('other')
  })
  it('查看命令按需给键名加引号', () => {
    expect(readCommand('hash', 'user:1')).toBe('HSCAN user:1 0 COUNT 100')
    expect(readCommand('string', 'my key')).toBe('GET "my key"')
    expect(readCommand('zset', '"\\xff"')).toBe('ZRANGE "\\xff" 0 99 WITHSCORES')
    expect(readCommand('other', 'x')).toBe('TYPE x')
  })
})

describe('单元格与字节', () => {
  it('字符串、二进制、截断', () => {
    expect(Array.from(cellBytes('中')!)).toEqual([0xe4, 0xb8, 0xad])
    expect(Array.from(cellBytes({ $bin: btoa('ÿ\u0000'), len: 2 })!)).toEqual([0xff, 0])
    expect(isPartial({ $bin: btoa('ab'), len: 10 })).toBe(true)
    expect(isPartial({ $trunc: 'abc', len: 9 })).toBe(true)
    expect(isPartial('abc')).toBe(false)
    expect(fullLength({ $trunc: 'abc', len: 9 })).toBe(9)
    expect(fullLength('中')).toBe(3)
  })
  it('合法 UTF-8 写成字符串，否则 $bin', () => {
    expect(bytesToCell(new Uint8Array([0x61, 0x62]))).toBe('ab')
    expect(bytesToCell(new Uint8Array([0xff, 0x00]))).toEqual({ $bin: btoa('ÿ\u0000'), len: 2 })
    expect(decodeUtf8(new Uint8Array([0xc3]))).toBeNull()
  })
  it('十六进制编辑框', () => {
    const b = new Uint8Array(Array.from({ length: 20 }, (_, i) => i))
    const txt = hexText(b)
    expect(txt.split('\n')).toHaveLength(2)
    expect(Array.from(parseHexText(txt)!)).toEqual(Array.from(b))
    expect(parseHexText('0x0a ff')).toEqual(new Uint8Array([10, 255]))
    expect(parseHexText('abc')).toBeNull()
    expect(parseHexText('zz')).toBeNull()
  })
  it('图片文件头', () => {
    expect(imageMime(new Uint8Array([0x89, 0x50, 0x4e, 0x47, 0x0d]))).toBe('image/png')
    expect(imageMime(new Uint8Array([0xff, 0xd8, 0xff, 0xe0]))).toBe('image/jpeg')
    expect(imageMime(new Uint8Array([0x52, 0x49, 0x46, 0x46, 0, 0, 0, 0, 0x57, 0x45, 0x42, 0x50]))).toBe('image/webp')
    expect(imageMime(new Uint8Array([0x61]))).toBe('')
  })
  it('像 JSON 的文本', () => {
    expect(looksLikeJSON(' {"a": 1} ')).toBe(true)
    expect(looksLikeJSON('[1, 2')).toBe(false)
    expect(looksLikeJSON('42')).toBe(false)
  })
})

describe('提交前补全变更', () => {
  const cols: ResultColumn[] = [{ name: 'index', type: '', kind: 'int', origin: 'index' }, { name: 'value', type: '', kind: 'text', origin: 'value' }]
  const rows = [['0', 'a'], ['1', { $trunc: 'bbb', len: 99 }], ['2', 'c']]
  it('列表的删除带上原来的值，截断的值不带', () => {
    const out = prepareChanges('list', [{ op: 'delete', key: { index: '2' } }, { op: 'delete', key: { index: '1' } }, { op: 'update', key: { index: '0' }, set: { value: 'x' }, old: { value: 'a' } }], cols, rows)
    expect(out[0]).toEqual({ op: 'delete', key: { index: '2' }, old: { value: 'c' } })
    expect(out[1]).toEqual({ op: 'delete', key: { index: '1' } })
    expect(out[2].op).toBe('update')
  })
  it('其他类型原样', () => {
    const ch = [{ op: 'delete', key: { field: 'f' } }]
    expect(prepareChanges('hash', ch, cols, rows)).toBe(ch)
  })
})

describe('新建键的值', () => {
  const base = { text: '', pairs: [], lines: '' }
  it('按类型组装', () => {
    expect(newKeyValue('string', { ...base, text: ' hi ' })).toBe(' hi ')
    expect(JSON.parse(newKeyValue('hash', { ...base, pairs: [{ a: 'name', b: 'alice' }, { a: '', b: '' }] }))).toEqual({ name: 'alice' })
    // 字段按填写的顺序（整数样的字段名也不提前）
    expect(newKeyValue('stream', { ...base, pairs: [{ a: 'zeta', b: '1' }, { a: '10', b: 'x' }, { a: '2', b: '"y"' }] })).toBe('{"zeta":"1","10":"x","2":"\\"y\\""}')
    expect(JSON.parse(newKeyValue('zset', { ...base, pairs: [{ a: 'm', b: ' 2.5 ' }] }))).toEqual({ m: 2.5 })
    expect(JSON.parse(newKeyValue('list', { ...base, lines: 'a\r\nb\n\nc' }))).toEqual(['a', 'b', 'c'])
    expect(newKeyValue('ReJSON-RL', { ...base, text: ' {"a": 1} ' })).toBe('{"a": 1}')
  })
  it('不合法的值报错（message 为词条键）', () => {
    expect(() => newKeyValue('hash', base)).toThrow('redis.newKey.needValue')
    expect(() => newKeyValue('hash', { ...base, pairs: [{ a: '', b: 'v' }] })).toThrow('redis.newKey.needField')
    expect(() => newKeyValue('zset', { ...base, pairs: [{ a: 'm', b: 'x' }] })).toThrow('redis.newKey.badScore')
    expect(() => newKeyValue('ReJSON-RL', { ...base, text: '{bad' })).toThrow('redis.newKey.badJson')
    expect(() => newKeyValue('set', base)).toThrow('redis.newKey.needValue')
  })
})

describe('时长', () => {
  it('短格式', () => {
    expect(shortDuration(42)).toBe('42s')
    expect(shortDuration(3661)).toBe('1h 1m')
    expect(shortDuration(90061)).toBe('1d 1h')
    expect(shortDuration(-1)).toBe('')
  })
})
