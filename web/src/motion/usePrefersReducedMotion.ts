import { useSyncExternalStore } from 'react'

const QUERY = '(prefers-reduced-motion: reduce)'
const subscribers = new Set<() => void>()
let mediaQuery: MediaQueryList | null = null

function getMediaQuery() {
  if (!mediaQuery && typeof window !== 'undefined') mediaQuery = window.matchMedia(QUERY)
  return mediaQuery
}

function getSnapshot() {
  return getMediaQuery()?.matches ?? false
}

function subscribe(onChange: () => void) {
  const media = getMediaQuery()
  subscribers.add(onChange)
  if (subscribers.size === 1) media?.addEventListener('change', emitChange)
  return () => {
    subscribers.delete(onChange)
    if (subscribers.size === 0) media?.removeEventListener('change', emitChange)
  }
}

function emitChange() {
  subscribers.forEach((subscriber) => subscriber())
}

export function usePrefersReducedMotion() {
  return useSyncExternalStore(subscribe, getSnapshot, () => false)
}
