// Redis 的控制台语言 redis（注册点，待 Redis 驱动负责人补全）。
// 现在：纯文本编辑，按行切分（一行一条命令，# 开头的注释行跳过，行末反斜杠续行），没有格式化。
// 要补的：命令名高亮与补全（命令表 + 按结构快照补常用键前缀）；与服务端完全一致的切分（引号与转义，见 docs/drivers.md §6）。
import { registerLanguage, pickAt, splitLines } from '../registry'

const split = (text: string) => splitLines(text, { comments: ['#'], continuation: true })

registerLanguage('redis', {
  extension: () => [],
  split,
  statementAt: (text, cursor) => pickAt(split(text), text, cursor),
  example: 'HGETALL user:1',
})
