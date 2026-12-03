import { describe, expect, it } from 'vitest'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { argAt, globEscape, keyArg, needsQuote, parseArgs, quoteArg, quoteRedis, splitRedis, statementAround } from './syntax'

// 与服务端 internal/driver/redis 共用的切分与参数用例
const casesPath = fileURLToPath(new URL('../../../../lemi-service/internal/driver/redis/testdata/split_cases.json', import.meta.url))
interface Case { name: string; input: string; statements: string[]; startLines?: number[]; args?: string[][]; argsHex?: string[][]; error?: boolean }
const cases: Case[] = JSON.parse(readFileSync(casesPath, 'utf8'))

/** JS 字符串按 Latin-1 码位转十六进制（\xHH 解析出来的字符都在 0–255 之间） */
const hexOf = (s: string) => [...s].map((c) => c.charCodeAt(0).toString(16).padStart(2, '0')).join('')

describe('与服务端共用的切分与参数用例', () => {
  for (const c of cases) {
    it(c.name, () => {
      const got = splitRedis(c.input)
      expect(got.map((s) => s.text)).toEqual(c.statements)
      for (const s of got) expect(c.input.slice(s.start, s.end)).toBe(s.text)
      if (c.startLines) expect(got.map((s) => s.startLine)).toEqual(c.startLines)
      if (c.error) {
        expect(got.some((s) => !!parseArgs(s.text).error)).toBe(true)
        return
      }
      for (const s of got) expect(parseArgs(s.text).error, s.text).toBeUndefined()
      if (c.args) expect(got.map((s) => parseArgs(s.text).tokens.map((t) => t.value))).toEqual(c.args)
      if (c.argsHex) expect(got.map((s) => parseArgs(s.text).tokens.map((t) => hexOf(t.value)))).toEqual(c.argsHex)
    })
  }
})

describe('参数位置', () => {
  it('光标在参数里与参数之后', () => {
    expect(argAt('HGET user:1 na', 14)).toMatchObject({ index: 2, prefix: 'na' })
    expect(argAt('HGET user:1 ', 12)).toMatchObject({ index: 2, prefix: '' })
    expect(argAt('HG', 2)).toMatchObject({ index: 0, prefix: 'HG' })
    expect(argAt('', 0)).toMatchObject({ index: 0, prefix: '' })
  })
  it('未闭合的引号算作正在输入的参数', () => {
    expect(argAt('SET "my ke', 10)).toMatchObject({ index: 1, prefix: 'my ke' })
  })
  it('参数的位置', () => {
    const p = parseArgs('SET "a b"  c')
    expect(p.tokens.map((t) => [t.start, t.end, t.quoted])).toEqual([[0, 3, false], [4, 9, true], [11, 12, false]])
  })
})

describe('光标所在的语句', () => {
  const src = 'GET a\n\n  HGETALL b  \n# x\n'
  it('语句里与同一行之后', () => {
    expect(statementAround(src, 3)?.text).toBe('GET a')
    expect(statementAround(src, 5)?.text).toBe('GET a')
    expect(statementAround(src, 20)?.text).toBe('HGETALL b')
  })
  it('空行与注释里没有语句', () => {
    expect(statementAround(src, 6)).toBeUndefined()
    expect(statementAround(src, src.length)).toBeUndefined()
  })
})

describe('引号', () => {
  it('需要时才加引号', () => {
    expect(quoteArg('user:1')).toBe('user:1')
    expect(quoteArg('my key')).toBe('"my key"')
    expect(quoteArg('')).toBe('""')
    expect(quoteArg('a"b')).toBe('"a\\"b"')
    expect(quoteArg('张三')).toBe('张三')
    expect(needsQuote('a\\b')).toBe(true)
  })
  it('转义控制字符，中文原样', () => {
    expect(quoteRedis('a\nb\t\u0000中')).toBe('"a\\nb\\t\\x00中"')
  })
  it('引号形式往返', () => {
    for (const s of ['', 'a b', 'x"y', 'line\nnext', '\u0001\u007f', "it's", '\\']) {
      expect(parseArgs(quoteRedis(s)).tokens.map((t) => t.value)).toEqual([s])
    }
  })
  it('接口里的键名写成控制台参数', () => {
    expect(keyArg('user:1')).toBe('user:1')
    expect(keyArg('"\\xff\\x00abc"')).toBe('"\\xff\\x00abc"')
    expect(keyArg('my key')).toBe('"my key"')
    expect(keyArg('""')).toBe('""')
    // 以引号开头但不是完整转义形式的（不会由服务端产生），整体当作原文加引号
    expect(keyArg('"a')).toBe('"\\"a"')
  })
  it('glob 转义', () => {
    expect(globEscape('a*b?[c]\\')).toBe('a\\*b\\?\\[c\\]\\\\')
  })
})
