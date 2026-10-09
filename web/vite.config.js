import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'
import { referrerPolicyFor, shellWithPolicy } from './src/referrerPolicy.js'

// routeReferrerPolicy serves each page under the referrer policy flip web
// gives it (src/referrerPolicy.js), so development and the browser tests see
// production's policy boundary. The built shell states no-referrer before
// anything it loads (issue #194) and the server rewrites it for /authorize;
// in development Vite injects its own scripts ahead of the shell's <meta>,
// so the dev server sends the policy as a header too.
function routeReferrerPolicy() {
  const policyOf = url => referrerPolicyFor(new URL(url, 'http://localhost').pathname)
  return {
    name: 'route-referrer-policy',
    configureServer(server) {
      server.middlewares.use((req, res, next) => {
        res.setHeader('Referrer-Policy', policyOf(req.originalUrl ?? req.url))
        next()
      })
    },
    transformIndexHtml: {
      order: 'pre',
      handler: (html, { server, originalUrl }) => server ? shellWithPolicy(html, policyOf(originalUrl)) : html,
    },
  }
}

// https://vite.dev/config/
export default defineConfig({
  plugins: [react(), routeReferrerPolicy()],
  server: {
    proxy: {
      '/api': 'http://127.0.0.1:8000',
    },
  },
})
