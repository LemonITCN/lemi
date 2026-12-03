// Redis 驱动的网页版部分（docs/drivers/redis.md §15）：
//   - 控制台语言 redis：着色、命令 / 键名 / 哈希字段补全、参数提示（language.ts），与服务端一致的切分（syntax.ts）；
//   - 表格页换成键视图（KeyView.vue，按类型编辑）；
//   - 对象树：库节点显示为 db0，新建键、按模式删除、清空库用专用对话框；
//   - 监控：大键分析与慢日志的专用面板。
// 界面部分都经 registerDriverUI 登记（src/drivers/registry.ts）。
import type { Component } from 'vue'
import { pickAt, registerDriverUI, registerLanguage, type DriverNodeContext } from '../registry'
import { dangerReason, redisExtension } from './language'
import { keyArg, splitRedis } from './syntax'
import { openDialog } from '@/lib/dialogs'
import { errorText } from '@/i18n'
import { useTabs } from '@/stores/tabs'
import { useToast } from '@/stores/toast'
import { openers } from '@/stores/conns'

registerLanguage('redis', {
  extension: (schema) => redisExtension(schema),
  split: splitRedis,
  statementAt: (text, cursor) => pickAt(splitRedis(text), text, cursor),
  example: 'HGETALL user:1',
  // 表格页「在控制台打开」：键视图自己按类型生成查看命令，这里只给类型
  browseTemplate: (table) => `TYPE ${keyArg(table)}`,
  danger: dangerReason,
})

/** 对象树动作用专用对话框：出错时提示，完成后刷新节点所在的层。 */
function dialogAction<R>(load: () => Promise<{ default: Component }>, after?: (ctx: DriverNodeContext, r: R) => void) {
  return (ctx: DriverNodeContext) => {
    load()
      .then((m) => openDialog<R>(m.default, { conn: ctx.conn, node: ctx.node }))
      .then((r) => {
        if (!r) return
        ctx.refresh()
        after?.(ctx, r)
      })
      .catch((e) => useToast().error(errorText(e)))
  }
}

registerDriverUI('redis', {
  label: (n) => (n.kind === 'database' ? 'db' + n.name : undefined),
  dataView: () => import('./KeyView.vue'),
  actions: {
    // 新建键后直接打开它的键视图
    new_key: dialogAction<{ db: string; key: string }>(() => import('./NewKeyDialog.vue'), (ctx, r) => openers.table(useTabs(), ctx.conn, r.db, r.key)),
    delete_keys: dialogAction<boolean>(() => import('./DeleteKeysDialog.vue')),
    flush: dialogAction<boolean>(() => import('./FlushDialog.vue')),
  },
  monitorPanels: {
    bigkeys: () => import('./BigKeysPanel.vue'),
    slow: () => import('./SlowLogPanel.vue'),
  },
})
