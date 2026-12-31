// No database editor code is imported by the shell. A saved workspace joins
// this list only while local recovery is enabled for that profile.
const flushers = new Set<() => Promise<void>>()
let changed: ((active: boolean) => void) | undefined

export function onRecoveryActive(callback?: (active: boolean) => void) {
  changed = callback
  changed?.(!!flushers.size)
}

export function registerRecovery(flush: () => Promise<void>) {
  flushers.add(flush)
  if (flushers.size === 1) changed?.(true)
  return () => { if (flushers.delete(flush) && !flushers.size) changed?.(false) }
}

export async function flushRecoveries() {
  const completed = await Promise.allSettled([...flushers].map(flush => flush()))
  for (const result of completed) if (result.status === 'rejected') throw result.reason
}
