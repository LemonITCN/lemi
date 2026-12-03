// 数据库工具页（设置 → 数据库工具）的数据与纯函数：GET /admin/dumptools 的 families（docs/spec.md §23.2）。

export interface ToolVersion {
  version: string
  series: string
  /** 清单里有本平台的包 */
  available: boolean
  installed: boolean
  /** bundled（数据目录里下载的）| preinstalled（镜像预装） */
  source?: string
  file?: string
  size_bytes?: number
}

export interface ToolFamily {
  /** mysql | postgres | mongo */
  id: string
  name: string
  /** 这一族的程序，例如 pg_dump、pg_restore、psql */
  programs: string[]
  platform: string
  platform_error?: string
  versions: ToolVersion[]
  /** 管理员指定的程序路径：程序名 → 绝对路径 */
  custom?: Record<string, string>
  custom_version?: string
  custom_error?: string
}

/** 工具族的显示名：translate 给出词条（backup.tools.family.<id>）时用它，否则用服务端的名称。 */
export function familyLabel(f: Pick<ToolFamily, 'id' | 'name'>, translate: (key: string) => string | undefined): string {
  return translate(`backup.tools.family.${f.id}`) || f.name || f.id
}

/** 自定义路径表单的初值：每个程序一项，已保存的路径填进去。 */
export function toolPaths(f?: Pick<ToolFamily, 'programs' | 'custom'>): Record<string, string> {
  return Object.fromEntries((f?.programs || []).map((p) => [p, f?.custom?.[p] || '']))
}
