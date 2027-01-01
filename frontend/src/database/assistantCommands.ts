import type { DBObject } from './api'
import { assistantName, type AssistantPick } from './assistant.ts'
import { assistantExamples, assistantScenes, sceneGroups, type AssistantAction } from './assistantScenes.ts'
import { baseTable } from './dialect.ts'

type Command = { label: string; detail: string } & (
  { table: DBObject } | { action: AssistantAction; example?: string }
)
const actions = sceneGroups.flatMap(group => group.actions)
const normalized = (s: string) => s.replace(/\s/g, '').toLowerCase()
export function matchesScene(action: AssistantAction, keyword: string) {
  const scene = assistantScenes[action]
  return !keyword || normalized(scene.label + ' ' + action).includes(normalized(keyword))
}
export function matchesExample(item: typeof assistantExamples[number], keyword: string) {
  return !keyword || normalized(item.label + ' ' + item.text).includes(normalized(keyword))
}

// Allow natural Chinese text such as "查询@订单". Ordinary typing, email
// addresses and SQL division should not trigger scans of the object tree.
export const commandToken = (question: string) =>
  /(?:^|[\s，。；、：（【]|\p{Script=Han}(?=@))([@/])([\p{L}\p{M}\p{N}_$.-]{0,128})$/u.exec(question)

export function assistantCommands(question: string, tables: DBObject[], picks: AssistantPick[]) {
  const token = commandToken(question)
  if (!token) return
  const key = normalized(token[2])
  const remove = token[2].length + 1
  const choices: Command[] = []
  if (token[1] === '@') {
    if (picks.length >= 8) return
    const selected = new Set(picks.map(item => item.table.name))
    for (const table of tables) {
      if (!baseTable(table) || selected.has(table.name) || !assistantName(table.name)) continue
      const path = [table.catalog, table.schema].filter(Boolean).join('.')
      if (key && !(path + '.' + table.name).toLowerCase().includes(key)) continue
      choices.push({ table, label: table.name, detail: path || '表' })
      if (choices.length === 8) break
    }
  } else {
    for (const action of actions) {
      if (matchesScene(action, key)) choices.push({ action, label: assistantScenes[action].label, detail: assistantScenes[action].hint })
    }
    if (key) for (const item of assistantExamples) {
      if (matchesExample(item, key)) choices.push({ action: item.action, label: item.label, detail: item.text, example: item.text })
    }
  }
  return choices.length ? { choices, remove } : undefined
}
