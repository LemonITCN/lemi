import { readdirSync, readFileSync, statSync } from 'node:fs'
import { join, relative } from 'node:path'
import { describe, expect, it } from 'vitest'
import { ZOOM_LEVELS, normalizeZoom, stepZoom } from './zoom'

describe('程序内缩放档位', () => {
  it('存储里的值收成合法档位', () => {
    expect(normalizeZoom(1.25)).toBe(1.25)
    expect(normalizeZoom('1.5')).toBe(1.5)
    expect(normalizeZoom(1.2)).toBe(1.25)
    expect(normalizeZoom(9)).toBe(2)
    expect(normalizeZoom(0.1)).toBe(0.67)
    for (const bad of [null, undefined, 'abc', NaN, 0, -1, Infinity, {}]) expect(normalizeZoom(bad), String(bad)).toBe(1)
  })

  it('按档位放大缩小，到头不变', () => {
    expect(stepZoom(1, 1)).toBe(1.1)
    expect(stepZoom(1, -1)).toBe(0.9)
    expect(stepZoom(1.1, 1)).toBe(1.25)
    expect(stepZoom(ZOOM_LEVELS[0], -1)).toBe(ZOOM_LEVELS[0])
    expect(stepZoom(ZOOM_LEVELS[ZOOM_LEVELS.length - 1], 1)).toBe(ZOOM_LEVELS[ZOOM_LEVELS.length - 1])
  })
})

// html 上的 zoom 会把 vh / vw 也乘上缩放（放大后弹窗高过屏幕），样式里一律写成 calc(70vh / var(--app-zoom))
describe('样式里的视口单位要按缩放折算', () => {
  const root = join(__dirname, '..')
  const files: string[] = []
  const walk = (dir: string) => {
    for (const name of readdirSync(dir)) {
      const p = join(dir, name)
      if (statSync(p).isDirectory()) walk(p)
      else if (/\.(vue|css|ts)$/.test(name) && !name.endsWith('.test.ts')) files.push(p)
    }
  }
  walk(root)

  it('没有未折算的 vh / vw', () => {
    expect(files.length).toBeGreaterThan(100)
    expect('max-height: 70vh;'.match(/(?<![\w.#-])\d*\.?\d+(?:d|s|l)?v(?:h|w|min|max)\b(?!\s*\/\s*var\(--app-zoom\))/g)).toEqual(['70vh'])
    const bad: string[] = []
    const re = /(?<![\w.#-])\d*\.?\d+(?:d|s|l)?v(?:h|w|min|max)\b(?!\s*\/\s*var\(--app-zoom\))/g
    for (const f of files) {
      readFileSync(f, 'utf8').split('\n').forEach((line, i) => {
        for (const m of line.matchAll(re)) bad.push(`${relative(root, f)}:${i + 1} ${m[0]}`)
      })
    }
    expect(bad).toEqual([])
  })
})
