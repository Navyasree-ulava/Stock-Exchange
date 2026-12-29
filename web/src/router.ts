import { useSyncExternalStore } from 'react'

const listeners = new Set<() => void>()
const changed = () => listeners.forEach((l) => l())
window.addEventListener('popstate', changed)

export function go(path: string, replace = false) {
  if (path === location.pathname) return
  history[replace ? 'replaceState' : 'pushState'](null, '', path)
  window.scrollTo(0, 0)
  changed()
}

export function usePath(): string {
  return useSyncExternalStore(
    (l) => {
      listeners.add(l)
      return () => listeners.delete(l)
    },
    () => location.pathname,
  )
}
