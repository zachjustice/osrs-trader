// THROWAWAY: local billing prototype. No proxy, real identity or live writes.
import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'
import tailwindcss from '@tailwindcss/vite'
import sessions from './tests/fixtures/session-responses.json' with { type: 'json' }

export default defineConfig({
  server: { watch: { usePolling: true } },
  define: { 'import.meta.env.VITE_BILLING_PROTOTYPE': JSON.stringify('1') },
  plugins: [
    react(),
    tailwindcss(),
    {
      name: 'billing-prototype-fixtures',
      configureServer(server) {
        server.middlewares.use((req, res, next) => {
          if (!req.url?.startsWith('/api/')) return next()
          res.setHeader('Content-Type', 'application/json')
          res.setHeader('Cache-Control', 'no-store')
          if (req.url === '/api/me' && req.method === 'GET') {
            res.end(JSON.stringify(sessions.me.body))
            return
          }
          res.statusCode = 409
          res.end(
            JSON.stringify({
              code: 'prototype',
              detail: 'Prototype: no live requests.',
            }),
          )
        })
      },
    },
  ],
})
