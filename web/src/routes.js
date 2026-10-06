// The client's page registry. Every path here is also registered, with the
// matching page policy, in internal/tradelog/web/web.go's routes(), which
// serves the shell on direct navigation; a later page adds itself to both.
// access is what the client enforces on client-side navigation:
//   public   -- no Account is resolved;
//   account  -- a signed-in Account, pending or verified;
//   verified -- a signed-in, verified Account (pending sees a restricted view).
export const routes = {
  '/': { access: 'verified', wide: true },
  '/account': { access: 'account' },
  '/account/email': { access: 'account' },
  '/account/password': { access: 'account' },
  '/account/profile': { access: 'account' },
  '/account/sessions': { access: 'account' },
  '/account/devices': { access: 'account' },
  '/authorize': { access: 'account', wide: true },
  '/change-email/confirm': { access: 'public' },
  '/history': { access: 'verified', wide: true },
  '/login': { access: 'public' },
  '/register': { access: 'public' },
  '/settings': { access: 'verified', wide: true },
  '/verify-email': { access: 'public' },
  '/forgot-password': { access: 'public' },
  '/reset-password': { access: 'public' },
  '/reactivate': { access: 'public' },
}
