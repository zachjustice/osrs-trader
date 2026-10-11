import { createContext, useContext, useSyncExternalStore } from 'react'
import type { Session } from '../infrastructure/session'

const SessionContext = createContext<Session | null>(null)
export const SessionProvider = SessionContext.Provider
export function useSession() {
  const session = useContext(SessionContext)
  if (!session) throw new Error('Session provider missing.')
  return session
}
export function useIdentity() {
  const session = useSession()
  return useSyncExternalStore(session.subscribe, session.getSnapshot)
}
