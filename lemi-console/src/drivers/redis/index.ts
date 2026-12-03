// Redis 驱动的网页版部分（docs/drivers/redis.md §15）：
//   - 控制台语言 redis：着色、命令 / 键名 / 哈希字段补全、参数提示（language.ts），与服务端一致的切分（syntax.ts）；
//   - 表格页换成键视图（KeyView.vue，按类型编辑）；
//   - 对象树：库节点显示为 db0，新建键、按模式删除、清空库用专用对话框；
//   - 监控：大键分析与慢日志的专用面板。
import { pickAt, registerDataView, registerLanguage, registerMonitorPanel, registerNavAction, registerNavLabel } from '../registry'
import { confirmNeeded, redisExtension } from './language'
import { keyArg, splitRedis } from './syntax'
import { openDialog } from '@/lib/dialogs'
import { useTabs } from '@/stores/tabs'
import { openers } from '@/stores/conns'

registerLanguage('redis', {
  extension: (schema) => redisExtension(schema),
  split: splitRedis,
  statementAt: (text, cursor) => pickAt(splitRedis(text), text, cursor),
  example: 'HGETALL user:1',
  // 表格页「在控制台打开」：键视图自己按类型生成查看命令，这里只给类型
  browseTemplate: (table) => `TYPE ${keyArg(table)}`,
  confirm: confirmNeeded,
})

registerDataView('keyvalue', () => import('./KeyView.vue'))

registerNavLabel('redis', (n) => (n.kind === 'database' ? 'db' + n.name : undefined))

registerNavAction('redis', 'new_key', async ({ conn, node, done }) => {
  const comp = (await import('./NewKeyDialog.vue')).default
  const r = await openDialog<{ db: string; key: string }>(comp, { conn, node })
  if (!r) return
  done()
  openers.table(useTabs(), conn, r.db, r.key)
})

registerNavAction('redis', 'delete_keys', async ({ conn, node, done }) => {
  const comp = (await import('./DeleteKeysDialog.vue')).default
  if (await openDialog<boolean>(comp, { conn, node })) done()
})

registerNavAction('redis', 'flush', async ({ conn, node, done }) => {
  const comp = (await import('./FlushDialog.vue')).default
  if (await openDialog<boolean>(comp, { conn, node })) done()
})

registerMonitorPanel('redis', 'bigkeys', () => import('./BigKeysPanel.vue'))
registerMonitorPanel('redis', 'slow', () => import('./SlowLogPanel.vue'))
