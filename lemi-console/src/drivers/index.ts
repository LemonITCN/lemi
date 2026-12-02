// 驱动的前端部分（docs/drivers.md §11）：每个驱动在 src/drivers/<驱动 id>/index.ts 里登记自己的查询语言
// （编辑器语言、语句切分、格式化……，见 registry.ts），以后驱动特有的面板也放在各自目录。
// 这里一次加载全部驱动目录并导出注册表：用到语言的地方一律从 '@/drivers' 导入，保证已经登记。
import.meta.glob('./*/index.ts', { eager: true })

export * from './registry'
