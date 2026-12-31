import { useCallback, useEffect, useState } from 'react'

export type Theme = 'light' | 'dark'

const key = 'xuan:theme'
const query = '(prefers-color-scheme: dark)'

function match(): MediaQueryList | undefined {
  return typeof window !== 'undefined' && typeof window.matchMedia === 'function'
    ? window.matchMedia(query)
    : undefined
}

function system(): Theme {
  return match()?.matches ? 'dark' : 'light'
}

function saved(): Theme | undefined {
  const value = localStorage.getItem(key)
  return value === 'light' || value === 'dark' ? value : undefined
}

function paint(theme: Theme) {
  document.documentElement.dataset.theme = theme
}

/** Runs before the first paint so the stored theme never flashes light. */
export function initTheme() {
  paint(saved() ?? system())
}

export function useTheme() {
  const [theme, set] = useState<Theme>(() => saved() ?? system())
  useEffect(() => { paint(theme) }, [theme])
  useEffect(() => {
    // Follow the system only while the user has not picked a theme.
    const media = match()
    if (!media) return
    const change = () => {
      if (saved()) return
      set(system())
    }
    media.addEventListener('change', change)
    return () => media.removeEventListener('change', change)
  }, [])
  const toggle = useCallback(() => {
    set(current => {
      const next: Theme = current === 'dark' ? 'light' : 'dark'
      localStorage.setItem(key, next)
      return next
    })
  }, [])
  return { theme, toggle }
}
