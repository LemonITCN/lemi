// 控制台执行前要用户确认的语句（LanguageSpec.danger，任何环境都确认）：删库、删集合、删索引、无条件的批量删改、
// 删用户与角色、终止操作、主节点退位、锁写入、改名时覆盖目标集合，以及 runCommand / adminCommand 里的同类命令。
// 只看记号（字符串、注释里的字样不算）；服务端的分类（mshell）照样会检查，这里只是执行前的确认。
import { tokenize, type Tok } from './format'

/** 返回危险类别（i18n 键 mongodb.danger.<类别>），不危险时为空串。 */
export function dangerOf(stmt: string): string {
  const toks = tokenize(stmt)
  if (!toks) return ''
  const list = toks.filter((x) => x.t !== 'comment')
  const isOp = (x: Tok | undefined, s: string) => !!x && x.t === 'op' && x.s === s
  const word = (x: Tok | undefined) => (x && x.t === 'word' ? x.s : '')
  /** i 处是 ( 时，第一个参数是不是空对象或没有参数 */
  const emptyFirstArg = (i: number) => isOp(list[i + 1], ')') || (isOp(list[i + 1], '{') && isOp(list[i + 2], '}'))
  /** i 处是 ( 时，第一个参数对象的第一个键 */
  const firstKey = (i: number) => {
    if (!isOp(list[i + 1], '{')) return ''
    const k = list[i + 2]
    if (!k) return ''
    if (k.t === 'word') return k.s
    if (k.t === 'str') return k.s.slice(1, -1)
    return ''
  }
  for (let i = 1; i + 1 < list.length; i++) {
    if (!isOp(list[i - 1], '.') || !isOp(list[i + 1], '(')) continue
    const m = word(list[i])
    const owner = word(list[i - 2])
    switch (m) {
      case 'dropDatabase': return 'dropDatabase'
      case 'drop': return 'drop'
      case 'dropIndex': case 'dropIndexes': return 'dropIndex'
      case 'deleteMany': case 'remove': if (emptyFirstArg(i + 1)) return 'deleteAll'; break
      case 'updateMany': if (emptyFirstArg(i + 1)) return 'updateAll'; break
      case 'dropUser': case 'dropAllUsers': return 'dropUser'
      case 'dropRole': case 'dropAllRoles': return 'dropRole'
      case 'killOp': return 'killOp'
      case 'fsyncLock': return 'fsyncLock'
      case 'stepDown': if (owner === 'rs') return 'stepDown'; break
      case 'renameCollection': {
        // renameCollection(新名, true)：覆盖已有的目标集合
        let depth = 0
        for (let j = i + 1; j < list.length; j++) {
          const x = list[j]
          if (x.t === 'op' && (x.s === '(' || x.s === '[' || x.s === '{')) depth++
          else if (x.t === 'op' && (x.s === ')' || x.s === ']' || x.s === '}')) { if (--depth === 0) break }
          else if (depth === 1 && isOp(x, ',') && word(list[j + 1]) === 'true') return 'renameDrop'
        }
        break
      }
      case 'runCommand': case 'adminCommand': {
        const k = firstKey(i + 1)
        const byCmd: Record<string, string> = {
          dropDatabase: 'dropDatabase', drop: 'drop', dropIndexes: 'dropIndex', deleteIndexes: 'dropIndex', dropUser: 'dropUser',
          dropAllUsersFromDatabase: 'dropUser', dropRole: 'dropRole', dropAllRolesFromDatabase: 'dropRole', killOp: 'killOp',
          replSetStepDown: 'stepDown', fsync: 'fsync', delete: 'deleteDocs', renameCollection: 'renameCmd',
        }
        if (byCmd[k]) return byCmd[k]
        break
      }
    }
  }
  return ''
}
