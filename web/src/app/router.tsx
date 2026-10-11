import {
  createRootRouteWithContext,
  createRoute,
  createRouter,
  redirect,
  useRouter,
} from '@tanstack/react-router'
import type { RouterHistory } from '@tanstack/react-router'
import type { Session } from '../infrastructure/session'
import {
  authorizationHandle,
  crossesAuthorizationBoundary,
  loadDocument,
  prepareDocumentNavigation,
  rememberAuthorization,
  safeReturnPath,
  signInDestination,
} from '../infrastructure/navigation'
import { SignIn } from '../features/sign-in/SignIn'
import { Unavailable } from '../features/access/Unavailable'
import { Authorize } from '../features/authorization/Authorize'
import { Page } from '../ui/Page'
import { Shell } from './Shell'
import { Recovery } from './RecoveryBoundary'
import { useSession } from './runtime'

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
    notFoundComponent: () => (
      <Page title="Page not found">
        <p>This address does not point to a flip page.</p>
        <a href="/" referrerPolicy="no-referrer">
          Go Home
        </a>
      </Page>
    ),
  })
  const home = createRoute({
    getParentRoute: () => root,
    path: '/',
    component: () => (
      <Unavailable title="flip">
        <p>
          Discover the RuneLite companion here soon. Account holders can sign in
          to check their access.
        </p>
      </Unavailable>
    ),
  })
  const login = createRoute({
    getParentRoute: () => root,
    path: '/login',
    validateSearch: (search: Record<string, unknown>) => ({
      return_to: safeReturnPath(search.return_to) ?? undefined,
    }),
    component: function LoginRoute() {
      const { return_to: returnTo } = login.useSearch()
      const { session: current, loadDocument } = login.useRouteContext()
      const router = useRouter()
      return (
        <SignIn
          session={current}
          returnContext={
            returnTo ? '?return_to=' + encodeURIComponent(returnTo) : ''
          }
          onSignedIn={async () => {
            const destination = signInDestination(returnTo)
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
    component: () => (
      <Unavailable title="History">
        <p>Your completed Flip history will appear here in a later release.</p>
      </Unavailable>
    ),
  })
  const account = createRoute({
    getParentRoute: () => root,
    path: '/account',
    beforeLoad: guard,
    component: () => (
      <Unavailable title="Account">
        <p>
          Your Account is signed in. Account management returns in a later
          release.
        </p>
      </Unavailable>
    ),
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
  const supporting = (
    [
      ['/register', 'Create an Account'],
      ['/verify-email', 'Verify your email'],
      ['/forgot-password', 'Password recovery'],
      ['/reset-password', 'Reset your password'],
      ['/change-email/confirm', 'Confirm email change'],
      ['/reactivate', 'Account access'],
    ] as const
  ).map(([path, title]) =>
    createRoute({
      getParentRoute: () => root,
      path,
      component: () => <Unavailable title={title} />,
    }),
  )
  const oldAccountPages = (
    [
      '/account/email',
      '/account/password',
      '/account/profile',
      '/account/sessions',
      '/account/devices',
      '/settings',
    ] as const
  ).map((path) =>
    createRoute({
      getParentRoute: () => root,
      path,
      beforeLoad: guard,
      component: () => (
        <Unavailable title="Account">
          <p>
            Account controls are being consolidated here. Trading controls are
            in the RuneLite Plugin.
          </p>
        </Unavailable>
      ),
    }),
  )
  return createRouter({
    routeTree: root.addChildren([
      home,
      login,
      history,
      account,
      authorize,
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
