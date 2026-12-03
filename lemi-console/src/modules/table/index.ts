import { defineModule } from '@/modules/registry'

// 表格标签：TableTab 按连接的数据模型选通用表格页或驱动登记的专用视图（src/drivers/registry.ts 的 registerDataView）
export default defineModule({
  name: 'table',
  tabs: [{ type: 'table', icon: 'table', component: () => import('./TableTab.vue') }],
})
