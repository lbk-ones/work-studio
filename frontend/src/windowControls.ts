import { ref } from 'vue'
import { Window } from '@wailsio/runtime'

// F11 only changes the workspace layout. Wails' native fullscreen disables
// dragging and resizing, and would lose the user's normal window behaviour.
export const workspaceExpanded = ref(false)
export const maximised = ref(false)
export const pinned = ref(false)
export const pinPending = ref(false)
let revision = 0

function plainKey(event: KeyboardEvent) {
  return !event.defaultPrevented && !event.isComposing &&
    !event.altKey && !event.ctrlKey && !event.shiftKey && !event.metaKey
}

// Capture F11 before a terminal can send it to the remote host.
export function workspaceShortcut(event: KeyboardEvent) {
  if (event.key !== 'F11' || !plainKey(event)) return
  event.preventDefault()
  event.stopPropagation()
  if (!event.repeat) workspaceExpanded.value = !workspaceExpanded.value
}

// Let editors, menus and dialogs consume Escape before leaving the workspace.
export function workspaceEscape(event: KeyboardEvent) {
  if (!workspaceExpanded.value || event.key !== 'Escape' || event.repeat || !plainKey(event)) return
  if (event.target instanceof Element && event.target.closest('.xterm')) return
  const overlays = document.querySelectorAll('[role="dialog"], .ep-popper, .cm-tooltip-autocomplete, .work-menu, .session-popup')
  if (Array.from(overlays).some(el => el.getClientRects().length)) return
  event.preventDefault()
  workspaceExpanded.value = false
}

export function titleDoubleClick(event: MouseEvent) {
  const target = event.target
  if (target instanceof Element && getComputedStyle(target).getPropertyValue('--wails-draggable').trim() === 'drag')
    void toggleMaximise()
}

// Both title bars drive a single native window, including while the
// previous title bar is disappearing during a full-screen transition.
export async function togglePin() {
  if (pinPending.value) return
  pinPending.value = true
  try {
    const next = !pinned.value
    await Window.SetAlwaysOnTop(next)
    pinned.value = next
  } finally {
    pinPending.value = false
  }
}

export async function windowState() {
  const request = ++revision
  try {
    const current = await Window.IsMaximised()
    if (request === revision) maximised.value = current
  } catch {
    // Native controls are unavailable in browser-only previews.
  }
}

export async function toggleMaximise() {
  await Window.ToggleMaximise()
  await windowState()
}
