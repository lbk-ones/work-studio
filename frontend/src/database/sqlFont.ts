import { computed, ref } from 'vue'

function fontPreference(key: string, label: string, defaultSize: number, max: number) {
  const min = 10
  const current = ref(defaultSize)
  try {
    const saved = Number(localStorage.getItem(key))
    if (Number.isInteger(saved) && saved >= min && saved <= max) current.value = saved
  } catch { /* Persistent browser storage is optional. */ }

  const size = computed({
    get: () => current.value,
    set(value: number) {
      if (!Number.isFinite(value)) return
      const next = Math.min(max, Math.max(min, Math.round(value)))
      if (next === current.value) return
      current.value = next
      try { localStorage.setItem(key, String(next)) } catch { /* Keep the in-memory preference. */ }
    },
  })
  return { label, min, max, defaultSize, size }
}

// Both database workspaces share preferences. Keep the original editor key
// so existing wheel zoom levels remain in effect after an upgrade.
const browser = fontPreference('work-studio.database.browser.font-size', '对象浏览器', 12, 24)
const editor = fontPreference('work-studio.sql.font-size', 'SQL 编辑器', 13, 28)
export const databaseFonts = [browser, editor]
export const browserFontSize = browser.size
export const sqlFontSize = editor.size

export function zoomSqlFont(event: WheelEvent) {
  if ((!event.ctrlKey && !event.metaKey) || !event.deltaY) return
  event.preventDefault()
  event.stopPropagation()
  sqlFontSize.value -= Math.sign(event.deltaY)
}
