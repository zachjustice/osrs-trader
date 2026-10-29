import {
  createRootRouteWithContext,
  createRoute,
  createRouter,
  redirect,
  useRouter,
  useRouterState,
} from '@tanstack/react-router'
import type { RouterHistory } from '@tanstack/react-router'
import type { Session } from '../infrastructure/session'
import {
  authorizationHandle,
  crossesAuthorizationBoundary,
  loadDocument,
  prepareDocumentNavigation,
  rememberAuthorization,
  rememberConnection,
  rememberPurchase,
  rememberReturn,
  returnSearch,
  safeReturnPath,
  signInDestination,
} from '../infrastructure/navigation'
import { SignIn } from '../features/sign-in/SignIn'
import { Home } from '../features/home/Home'
import { NotFound, Reactivate } from '../features/access/Unavailable'
import { Register } from '../features/access/Register'
import { VerifyEmail } from '../features/access/Verification'
import {
  ConfirmEmailChange,
  ForgotPassword,
  ResetPassword,
} from '../features/access/Recovery'
import { Authorize } from '../features/authorization/Authorize'
import { ConfirmCharacter } from '../features/characters/ConfirmCharacter'
import { Account } from '../features/account/Account'
import { Billing } from '../features/billing/Billing'
import { BillingPrototype } from '../features/billing/Billing.prototype'
import { History } from '../features/history/History'
import { Shell } from './Shell'
import { Recovery } from './RecoveryBoundary'
import { useIdentity, useSession } from './runtime'

type Context = { session: Session; loadDocument: (path: string) => void }
function RouteRecovery() {
  const router = useRouter()
  const session = useSession()
  return (
    <Recovery
      retry={() => {
        session.retire()
        router.invalidate().catch(() => {})
      }}
    />
  )
}
export function createAppRouter(
  session: Session,
  options: {
    history?: RouterHistory
    loadDocument?: (path: string) => void
  } = {},
) {
  const root = createRootRouteWithContext<Context>()({
    beforeLoad: async ({ context }) => {
      await context.session.resolveIdentity()
    },
    component: Shell,
    errorComponent: RouteRecovery,
    notFoundComponent: function MissingPage() {
      return <NotFound signedIn={useIdentity().user !== null} />
    },
  })
  // Supporting journeys carry a validated return onward to sign-in, and a
  // Plugin request it names is remembered so verification can resume it.
  const returnTo = (search: Record<string, unknown>) => ({
    return_to: safeReturnPath(search.return_to) ?? undefined,
  })
  const home = createRoute({
    getParentRoute: () => root,
    path: '/',
    component: Home,
  })
  const login = createRoute({
    getParentRoute: () => root,
    path: '/login',
    validateSearch: returnTo,
    beforeLoad: ({ search }) => rememberReturn(search.return_to),
    component: function LoginRoute() {
      const { return_to: returnTo } = login.useSearch()
      const { session: current, loadDocument } = login.useRouteContext()
      const router = useRouter()
      const connecting = signInDestination(returnTo).startsWith('/authorize?')
      return (
        <SignIn
          session={current}
          returnContext={returnSearch(returnTo)}
          connecting={connecting}
          onSignedIn={async () => {
            const destination = await current.destinationAfterSignIn(returnTo)
            if (crossesAuthorizationBoundary('/login', destination)) {
              loadDocument(destination)
              return
            }
            await router.navigate({ href: destination, replace: true })
          }}
        />
      )
    },
  })
  const guard = ({
    context,
    location,
  }: {
    context: Context
    location: { pathname: string; searchStr: string }
  }) => {
    if (!context.session.getSnapshot().user) {
      const destination = safeReturnPath(location.pathname + location.searchStr)
      prepareDocumentNavigation('/login')
      return redirect({
        to: '/login',
        search: { return_to: destination ?? undefined },
        replace: true,
        reloadDocument: crossesAuthorizationBoundary(
          location.pathname,
          '/login',
        ),
      })
    }
  }
  const history = createRoute({
    getParentRoute: () => root,
    path: '/history',
    beforeLoad: guard,
    component: function HistoryRoute() {
      return <History session={useSession()} />
    },
  })
  const account = createRoute({
    getParentRoute: () => root,
    path: '/account',
    beforeLoad: guard,
    component: function AccountRoute() {
      const hash = useRouterState({ select: (router) => router.location.hash })
      const { loadDocument: navigateDocument } = account.useRouteContext()
      return (
        <Account
          session={useSession()}
          identity={useIdentity()}
          hash={hash}
          onSignedOut={() => navigateDocument('/login')}
        />
      )
    },
  })
  const authorize = createRoute({
    getParentRoute: () => root,
    path: '/authorize',
    validateSearch: (search: Record<string, unknown>) => ({
      request_id: authorizationHandle(search.request_id) ?? undefined,
    }),
    beforeLoad: (args) => {
      if (args.search.request_id) rememberAuthorization(args.search.request_id)
      return guard(args)
    },
    component: function AuthorizationRoute() {
      const { request_id: handle } = authorize.useSearch()
      const { session: current } = authorize.useRouteContext()
      return <Authorize session={current} handle={handle ?? null} />
    },
  })
  // The Plugin opens this page for a Character it detected; the handle is
  // remembered so it survives sign-in, registration and verification.
  const confirmCharacter = createRoute({
    getParentRoute: () => root,
    path: '/characters/confirm',
    validateSearch: (search: Record<string, unknown>) => ({
      connection: authorizationHandle(search.connection) ?? undefined,
    }),
    beforeLoad: (args) => {
      if (args.search.connection) rememberConnection(args.search.connection)
      return guard(args)
    },
    component: function ConfirmCharacterRoute() {
      const { connection } = confirmCharacter.useSearch()
      return (
        <ConfirmCharacter session={useSession()} handle={connection ?? null} />
      )
    },
  })
  const register = createRoute({
    getParentRoute: () => root,
    path: '/register',
    validateSearch: returnTo,
    beforeLoad: ({ search }) => rememberReturn(search.return_to),
    component: function RegisterRoute() {
      const { return_to: destination } = register.useSearch()
      const connecting =
        signInDestination(destination).startsWith('/authorize?')
      return (
        <Register
          session={useSession()}
          returnTo={destination}
          connecting={connecting}
        />
      )
    },
  })
  const forgotPassword = createRoute({
    getParentRoute: () => root,
    path: '/forgot-password',
    validateSearch: returnTo,
    component: function ForgotPasswordRoute() {
      const { return_to: destination } = forgotPassword.useSearch()
      return <ForgotPassword session={useSession()} returnTo={destination} />
    },
  })
  const supporting = (
    [
      ['/verify-email', VerifyEmail],
      ['/reset-password', ResetPassword],
      ['/change-email/confirm', ConfirmEmailChange],
    ] as const
  ).map(([path, Journey]) =>
    createRoute({
      getParentRoute: () => root,
      path,
      component: function SupportingRoute() {
        return <Journey session={useSession()} />
      },
    }),
  )
  const reactivate = createRoute({
    getParentRoute: () => root,
    path: '/reactivate',
    component: Reactivate,
  })
  const billing = createRoute({
    getParentRoute: () => root,
    path: '/billing',
    validateSearch: (search: Record<string, unknown>) => ({
      variant:
        import.meta.env.DEV &&
        import.meta.env.VITE_BILLING_PROTOTYPE === '1' &&
        typeof search.variant === 'string'
          ? search.variant
          : undefined,
      purchase_context:
        authorizationHandle(search.purchase_context) ?? undefined,
      purchase: authorizationHandle(search.purchase) ?? undefined,
    }),
    // A saved purchase context names an Account's own Character, so the
    // visitor signs in to that Account before the page restores it.
    beforeLoad: (args) => {
      if (!args.search.purchase_context) return
      rememberPurchase(args.search.purchase_context)
      return guard(args)
    },
    component: function BillingRoute() {
      const {
        purchase_context: context,
        purchase,
        variant,
      } = billing.useSearch()
      const { session: current, loadDocument } = billing.useRouteContext()
      const router = useRouter()
      const identity = useIdentity()
      if (
        import.meta.env.DEV &&
        import.meta.env.VITE_BILLING_PROTOTYPE === '1'
      ) {
        return (
          <BillingPrototype
            variant={variant ?? 'A'}
            onVariant={(next) => {
              router
                .navigate({
                  to: '/billing',
                  search: {
                    variant: next,
                    purchase_context: undefined,
                    purchase: undefined,
                  },
                  replace: true,
                })
                .catch(() => {})
            }}
          />
        )
      }
      return (
        <Billing
          session={current}
          status={
            identity.status === 'verified'
              ? 'verified'
              : identity.status === 'pending'
                ? 'pending'
                : 'anonymous'
          }
          context={context ?? null}
          purchase={purchase ?? null}
          onContext={(handle) => {
            const destination =
              '/billing?purchase_context=' + encodeURIComponent(handle)
            router
              .navigate({ to: '/register', search: { return_to: destination } })
              .catch(() => {})
          }}
          onCheckout={loadDocument}
        />
      )
    },
  })
  const oldAccountPages = (
    [
      ['/account/identity', 'profile'],
      ['/account/profile', 'profile'],
      ['/account/email', 'email'],
      ['/account/password', 'password'],
      ['/account/sessions', 'sessions'],
      ['/account/devices', 'devices'],
      ['/settings', 'trading-controls'],
    ] as const
  ).map(([path, hash]) =>
    createRoute({
      getParentRoute: () => root,
      path,
      beforeLoad: (args) => {
        const denied = guard(args)
        if (denied) return denied
        return redirect({ to: '/account', hash, replace: true })
      },
    }),
  )
  return createRouter({
    routeTree: root.addChildren([
      home,
      login,
      history,
      account,
      billing,
      authorize,
      confirmCharacter,
      register,
      forgotPassword,
      reactivate,
      ...supporting,
      ...oldAccountPages,
    ]),
    context: { session, loadDocument: options.loadDocument ?? loadDocument },
    ...(options.history ? { history: options.history } : {}),
    defaultPreload: false,
    defaultStaleTime: 0,
    defaultGcTime: 0,
    defaultPendingMs: 0,
    defaultPendingComponent: () => <p role="status">Loading flip…</p>,
    // Query owns response data. Route context and loader results carry no records.
  })
}
export type AppRouter = ReturnType<typeof createAppRouter>
// Failure reports name the matched route definition, never the location:
// paths and search state can carry handles and History inputs.
export function reportedRoute(router: AppRouter) {
  const id = router.state.matches.at(-1)?.routeId
  return id && id !== '__root__' ? id : 'unmatched'
}
declare module '@tanstack/react-router' {
  interface Register {
    router: AppRouter
  }
}
