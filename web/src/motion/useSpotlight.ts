import { useCallback, useRef } from 'react'
import type { PointerEventHandler } from 'react'
import { usePrefersReducedMotion } from './usePrefersReducedMotion'

export function useSpotlight<T extends HTMLElement>() {
  const ref = useRef<T>(null)
  const frameRef = useRef<number | null>(null)
  const pointRef = useRef({ x: 0, y: 0 })
  const reducedMotion = usePrefersReducedMotion()

  const onPointerMove: PointerEventHandler<T> = useCallback((event) => {
    if (reducedMotion || event.pointerType === 'touch') return
    pointRef.current = { x: event.clientX, y: event.clientY }
    if (frameRef.current !== null) return
    frameRef.current = requestAnimationFrame(() => {
      frameRef.current = null
      const element = ref.current
      if (!element) return
      const rect = element.getBoundingClientRect()
      element.style.setProperty('--mx', `${pointRef.current.x - rect.left}px`)
      element.style.setProperty('--my', `${pointRef.current.y - rect.top}px`)
    })
  }, [reducedMotion])

  const onPointerLeave: PointerEventHandler<T> = useCallback(() => {
    if (frameRef.current !== null) {
      cancelAnimationFrame(frameRef.current)
      frameRef.current = null
    }
  }, [])

  return { ref, onPointerMove, onPointerLeave }
}
