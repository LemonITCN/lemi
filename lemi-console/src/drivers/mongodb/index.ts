// MongoDB 的控制台语言 mongo（注册点，待 MongoDB 驱动负责人补全）。
// 现在：纯文本编辑，按空行分段切分（// 开头的注释行不单独成句），没有格式化。
// 要补的：JavaScript 风格的 mongo shell 高亮，按结构快照补全 db.<集合>.<方法> 与字段名；与服务端一致的切分
// （顶层的 ; 或换行分隔的完整表达式，括号、字符串、正则、模板字符串配平，见 docs/drivers.md §6）；
// browseTemplate（例如 db.<集合>.find(<过滤器>)，表格页「在控制台打开」用）。
import { registerLanguage, pickAt, splitBlocks } from '../registry'

const split = (text: string) => splitBlocks(text, ['//'])

registerLanguage('mongo', {
  extension: () => [],
  split,
  statementAt: (text, cursor) => pickAt(split(text), text, cursor),
  example: 'db.users.find({ age: { $gt: 18 } })',
})
