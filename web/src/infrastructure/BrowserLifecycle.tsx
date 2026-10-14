import { useEffect } from 'react'
import { flushSync } from 'react-dom'
import { useRouter } from '@tanstack/react-router'
import type { Session } from './session'
import {
  crossesAuthorizationBoundary,
  prepareDocumentNavigation,
} from './navigation'

// Browser events synchronize an external document with the Account lifetime.
// Every listener belongs to this adapter's mount and is removed on cleanup.
export function BrowserLifecycle({ session }: { session: Session }) {
  const router = useRouter()
  useEffect(() => {
    const refresh = () => {
      if (document.visibilityState === 'visible' && session.identityIsStale())
        router.invalidate().catch(() => {
          session.retire()
        })
    }
    const hide = (event: PageTransitionEvent) => {
      if (event.persisted) flushSync(() => session.retire())
    }
    const show = (event: PageTransitionEvent) => {
      if (event.persisted)
        router.invalidate().catch(() => {
          session.retire()
        })
    }
    const leaving = (event: MouseEvent) => {
      const link =
        event.target instanceof Element ? event.target.closest('a[href]') : null
      if (
        link instanceof HTMLAnchorElement &&
        link.origin === location.origin &&
        crossesAuthorizationBoundary(location.pathname, link.pathname)
      ) {
        link.referrerPolicy = 'no-referrer'
        if (
          !event.defaultPrevented &&
          event.button === 0 &&
          !event.metaKey &&
          !event.ctrlKey &&
          !event.altKey &&
          !event.shiftKey &&
          (!link.target || link.target === '_self') &&
          !link.hasAttribute('download')
        )
          prepareDocumentNavigation(link.pathname)
      }
    }
    const unsubscribeSession = session.subscribe(() => {
      if (session.getSnapshot().status === 'anonymous')
        prepareDocumentNavigation('/login')
    })
    // A location within the same page keeps its reading position and focus.
    // Only a different page starts at the top of its main landmark, unless
    // the page focused its own content on mount, as History does to return
    // to the Flip under investigation.
    const unsubscribe = router.subscribe('onResolved', (event) => {
      if (!event.pathChanged) return
      const main = document.getElementById('main')
      const active = document.activeElement
      if (main && active !== main && main.contains(active)) return
      main?.focus({ preventScroll: true })
      if (!event.toLocation.hash) window.scrollTo(0, 0)
    })
    document.addEventListener('click', leaving, true)
    window.addEventListener('focus', refresh)
    window.addEventListener('online', refresh)
    document.addEventListener('visibilitychange', refresh)
    window.addEventListener('pagehide', hide)
    window.addEventListener('pageshow', show)
    return () => {
      unsubscribe()
      unsubscribeSession()
      document.removeEventListener('click', leaving, true)
      window.removeEventListener('focus', refresh)
      window.removeEventListener('online', refresh)
      document.removeEventListener('visibilitychange', refresh)
      window.removeEventListener('pagehide', hide)
      window.removeEventListener('pageshow', show)
    }
  }, [router, session])
  return null
}
