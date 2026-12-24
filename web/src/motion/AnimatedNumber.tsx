import { useLayoutEffect, useRef, useState } from 'react'
import { usePrefersReducedMotion } from './usePrefersReducedMotion'

type Tween = { from: number; to: number; startedAt: number; duration: number }

type AnimatedNumberProps = {
  value: number | null | undefined
  decimals?: number
  prefix?: string
  suffix?: string
  placeholder?: string
  duration?: number
  initialDuration?: number
  className?: string
}

function easeOut(progress: number) {
  return 1 - Math.pow(1 - progress, 3)
}

function readMotionDuration(token: string, fallback: number) {
  if (typeof window === 'undefined') return fallback
  const value = getComputedStyle(document.documentElement).getPropertyValue(token).trim()
  const amount = Number.parseFloat(value)
  if (!Number.isFinite(amount)) return fallback
  return value.endsWith('s') && !value.endsWith('ms') ? amount * 1000 : amount
}

export function AnimatedNumber({
  value,
  decimals = 0,
  prefix = '',
  suffix = '',
  placeholder = '--',
  duration,
  initialDuration = 600,
  className = '',
}: AnimatedNumberProps) {
  const reducedMotion = usePrefersReducedMotion()
  const numericValue = typeof value === 'number' && Number.isFinite(value) ? value : null
  const [displayedValue, setDisplayedValue] = useState(0)
  const [isNumeric, setIsNumeric] = useState(numericValue !== null)
  const displayedRef = useRef(0)
  const targetRef = useRef<number | null>(null)
  const tweenRef = useRef<Tween | null>(null)
  const frameRef = useRef<number | null>(null)
  const hasTargetRef = useRef(false)

  useLayoutEffect(() => {
    if (frameRef.current !== null) {
      cancelAnimationFrame(frameRef.current)
      frameRef.current = null
    }

    if (numericValue === null) {
      targetRef.current = null
      tweenRef.current = null
      setIsNumeric(false)
      return
    }

    setIsNumeric(true)
    const previousTarget = targetRef.current
    const now = performance.now()
    if (reducedMotion) {
      targetRef.current = numericValue
      hasTargetRef.current = true
      displayedRef.current = numericValue
      tweenRef.current = null
      setDisplayedValue(numericValue)
      return
    }
    if (previousTarget === numericValue && hasTargetRef.current) return

    let current = displayedRef.current
    const activeTween = tweenRef.current
    if (activeTween) {
      const progress = Math.min(1, Math.max(0, (now - activeTween.startedAt) / activeTween.duration))
      current = activeTween.from + (activeTween.to - activeTween.from) * easeOut(progress)
      displayedRef.current = current
      setDisplayedValue(current)
    }

    const isFirstNumber = !hasTargetRef.current
    targetRef.current = numericValue
    hasTargetRef.current = true
    if (Math.abs(current - numericValue) < 0.0000001) {
      displayedRef.current = numericValue
      tweenRef.current = null
      setDisplayedValue(numericValue)
      return
    }

    const tween: Tween = {
      from: current,
      to: numericValue,
      startedAt: now,
      duration: isFirstNumber ? initialDuration : (duration ?? readMotionDuration('--duration-number', 420)),
    }
    tweenRef.current = tween

    const tick = (timestamp: number) => {
      const active = tweenRef.current
      if (!active) return
      const progress = Math.min(1, Math.max(0, (timestamp - active.startedAt) / active.duration))
      const next = active.from + (active.to - active.from) * easeOut(progress)
      displayedRef.current = next
      setDisplayedValue(next)
      if (progress >= 1 || document.visibilityState === 'hidden') {
        displayedRef.current = active.to
        setDisplayedValue(active.to)
        tweenRef.current = null
        frameRef.current = null
        return
      }
      frameRef.current = requestAnimationFrame(tick)
    }
    frameRef.current = requestAnimationFrame(tick)

    return () => {
      if (frameRef.current !== null) {
        cancelAnimationFrame(frameRef.current)
        frameRef.current = null
      }
    }
  }, [numericValue, decimals, duration, initialDuration, reducedMotion])

  const formatted = numericValue === null ? '' : `${prefix}${displayedValue.toFixed(Math.max(0, decimals))}${suffix}`
  return (
    <span className={`animated-number ${className}`.trim()} aria-label={numericValue === null ? placeholder : formatted}>
      <span className={`animated-number__value ${isNumeric ? 'is-visible' : ''}`} aria-hidden="true">{formatted}</span>
      <span className={`animated-number__placeholder ${isNumeric ? '' : 'is-visible'} ${className}`.trim()} aria-hidden="true">{placeholder}</span>
    </span>
  )
}
