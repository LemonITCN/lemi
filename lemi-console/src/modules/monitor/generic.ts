// 通用监控（docs/drivers.md §7）：GET /connections/{cid}/monitor 给出分区元数据，界面按元数据通用渲染。
// 这里是类型、取数与纯函数（指标取样、速率、按图分组、数值格式），GenericMonitor 与 vitest 共用。
import { api } from '@/api/client'
import { formatBytes } from '@/lib/meta'
import { isZh } from '@/i18n'
import { formatCompact, formatInt, formatMs, formatRate } from './format'

export interface MonitorAction { id: string; label: string; label_en: string; danger?: boolean }
export interface MetricDef { key: string; label: string; label_en: string; unit: string; rate?: boolean; chart?: string }
export interface MonitorSection {
  id: string; label: string; label_en: string; kind: 'table' | 'kv' | 'metrics'
  refresh_sec?: number; manage?: boolean; row_key?: string; actions?: MonitorAction[]; metrics?: MetricDef[]; help?: string; help_en?: string
}
export interface MonitorColumn { key: string; label: string; label_en?: string; kind?: string }
export interface MonitorData { columns?: MonitorColumn[]; rows?: Record<string, any>[]; values?: Record<string, string> }

/** 按界面语言取名称（英文缺省时用中文）。 */
export function loc(o: { label: string; label_en?: string }): string { return !isZh() && o.label_en ? o.label_en : o.label }

export function fetchSections(connId: string): Promise<{ generic: boolean; sections: MonitorSection[] }> {
  return api.get(`/connections/${connId}/monitor`)
}

export function fetchSection(connId: string, id: string): Promise<{ data: MonitorData; at: number }> {
  return api.get(`/connections/${connId}/monitor/${encodeURIComponent(id)}`)
}

export function runMonitorAction(connId: string, section: string, action: string, id: string) {
  return api.post(`/connections/${connId}/monitor/action`, { section, action, id })
}

/** 一次取样（各指标的原始值）。 */
export interface RawSample { at: number; values: Record<string, string> }
/** 曲线上的一个点（各指标的值，计数器已换算成每秒速率）。 */
export interface Point { at: number; values: Record<string, number | null> }

function num(s: string | undefined): number | null {
  if (s === undefined || s === null || s === '') return null
  const n = Number(s)
  return Number.isFinite(n) ? n : null
}

/**
 * 由相邻两次取样算一个点：普通指标取当前值；rate 指标按差值 ÷ 间隔（秒）得到每秒速率，
 * 没有上一次、间隔不为正或计数器变小（服务器重启）时为空。
 */
export function metricPoint(prev: RawSample | null, cur: RawSample, defs: MetricDef[]): Point {
  const out: Record<string, number | null> = {}
  for (const d of defs) {
    const v = num(cur.values[d.key])
    if (!d.rate) {
      out[d.key] = v
      continue
    }
    const p = prev ? num(prev.values[d.key]) : null
    const dt = prev ? (cur.at - prev.at) / 1000 : 0
    out[d.key] = v === null || p === null || dt <= 0 || v < p ? null : (v - p) / dt
  }
  return { at: cur.at, values: out }
}

/** 同一 chart 名的曲线画在一张图里（每张最多两条，多出的另起一张）；没有 chart 名的各自一张。 */
export function groupCharts(defs: MetricDef[]): MetricDef[][] {
  const out: MetricDef[][] = []
  const byName = new Map<string, MetricDef[][]>()
  for (const d of defs) {
    if (!d.chart) {
      out.push([d])
      continue
    }
    const groups = byName.get(d.chart) || []
    const last = groups[groups.length - 1]
    if (last && last.length < 2) last.push(d)
    else {
      const g = [d]
      groups.push(g)
      out.push(g)
    }
    byName.set(d.chart, groups)
  }
  return out
}

/** 按单位格式化指标值（count、bytes、percent、ms、ops、bytes_rate）；rate 的计数器按每秒显示。 */
export function formatMetric(d: Pick<MetricDef, 'unit' | 'rate'>, v: number | null | undefined): string {
  if (v === null || v === undefined || !Number.isFinite(v)) return '—'
  switch (d.unit) {
    case 'bytes': return d.rate ? formatRate(v) : formatBytes(v)
    case 'bytes_rate': return formatRate(v)
    case 'percent': return (Math.abs(v) < 10 && v % 1 ? v.toFixed(1) : String(Math.round(v * 10) / 10)) + '%'
    case 'ms': return formatMs(v)
    case 'ops': return formatCompact(v) + '/s'
  }
  return d.rate ? formatCompact(v) + '/s' : formatCompact(v)
}

/** 表格分区单元格的显示文本（按列的 kind）。 */
export function formatCell(kind: string | undefined, v: unknown): string {
  if (v === null || v === undefined || v === '') return '—'
  switch (kind) {
    case 'int': return formatInt(v)
    case 'bytes': { const n = Number(v); return Number.isFinite(n) ? formatBytes(n) : String(v) }
    case 'ms': return formatMs(v)
    case 'datetime': {
      if (typeof v === 'number') return new Date(v > 1e12 ? v : v * 1000).toLocaleString(isZh() ? 'zh-CN' : 'en-US')
      return String(v)
    }
  }
  return typeof v === 'object' ? JSON.stringify(v) : String(v)
}

/** 数值列右对齐。 */
export function numericColumn(kind: string | undefined): boolean { return kind === 'int' || kind === 'bytes' || kind === 'ms' }
