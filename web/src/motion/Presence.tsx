import { createContext, useContext, useLayoutEffect, useRef, useState } from 'react'
import type { AnimationEvent, ReactNode } from 'react'
import { usePrefersReducedMotion } from './usePrefersReducedMotion'

const PresenceLeavingContext = createContext(false)

export function usePresenceLeaving() {
  return useContext(PresenceLeavingContext)
}

type PresenceProps = {
  show: boolean
  duration?: number
  className?: string
  onExited?: () => void
  children: ReactNode
}

export function Presence({ show, duration = 200, className = '', onExited, children }: PresenceProps) {
  const reducedMotion = usePrefersReducedMotion()
  const [phase, setPhase] = useState<'present' | 'leaving' | 'absent'>(show ? 'present' : 'absent')
  const wasShowingRef = useRef(show)
  const exitStartedRef = useRef(false)
  const contentRef = useRef<ReactNode>(show ? children : null)
  const timerRef = useRef<number | null>(null)
  const completedRef = useRef(false)
  const onExitedRef = useRef(onExited)
  onExitedRef.current = onExited
  if (show && children !== null) contentRef.current = children

  const finishExit = () => {
    if (completedRef.current) return
    completedRef.current = true
    exitStartedRef.current = false
    if (timerRef.current !== null) {
      window.clearTimeout(timerRef.current)
      timerRef.current = null
    }
    setPhase('absent')
    onExitedRef.current?.()
  }

  useLayoutEffect(() => {
    if (show) {
      wasShowingRef.current = true
      exitStartedRef.current = false
      completedRef.current = false
      if (timerRef.current !== null) {
        window.clearTimeout(timerRef.current)
        timerRef.current = null
      }
      setPhase('present')
      return
    }

    if (reducedMotion) {
      if (!wasShowingRef.current && !exitStartedRef.current) return
      wasShowingRef.current = false
      exitStartedRef.current = false
      if (timerRef.current !== null) {
        window.clearTimeout(timerRef.current)
        timerRef.current = null
      }
      setPhase('absent')
      completedRef.current = true
      onExitedRef.current?.()
      return
    }

    if (!wasShowingRef.current) return
    wasShowingRef.current = false
    exitStartedRef.current = true
    completedRef.current = false
    setPhase('leaving')
    timerRef.current = window.setTimeout(finishExit, duration + 60)
    return () => {
      if (timerRef.current !== null) {
        window.clearTimeout(timerRef.current)
        timerRef.current = null
      }
    }
  }, [show, reducedMotion, duration])

  if ((!show && (phase === 'absent' || reducedMotion)) || (!show && !contentRef.current)) return null

  const isLeaving = !show && phase === 'leaving'
  const handleAnimationEnd = (event: AnimationEvent<HTMLDivElement>) => {
    if (!isLeaving || event.target !== event.currentTarget.firstElementChild) return
    if (!event.animationName.startsWith('presence-')) return
    finishExit()
  }

  return (
    <PresenceLeavingContext.Provider value={isLeaving}>
      <div
        className={`presence ${className} ${isLeaving ? 'is-leaving' : ''}`.trim()}
        aria-hidden={isLeaving ? 'true' : undefined}
        data-leaving={isLeaving ? 'true' : undefined}
        onAnimationEnd={handleAnimationEnd}
        style={{ '--presence-duration': `${duration}ms` } as React.CSSProperties}
      >
        {show ? children : contentRef.current}
      </div>
    </PresenceLeavingContext.Provider>
  )
}
