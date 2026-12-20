import { defineConfig } from 'vitest/config'
import react from '@vitejs/plugin-react'
import tailwindcss from '@tailwindcss/vite'
import {
  referrerPolicyFor,
  shellWithPolicy,
} from './src/infrastructure/referrer-policy.ts'

export default defineConfig(({ mode }) => ({
  plugins: [
    react(),
    tailwindcss(),
    {
      name: 'document-referrer-policy',
      configureServer(server) {
        server.middlewares.use((req, res, next) => {
          res.setHeader(
            'Referrer-Policy',
            referrerPolicyFor(
              new URL(req.originalUrl ?? req.url ?? '/', 'http://localhost')
                .pathname,
            ),
          )
          next()
        })
      },
      transformIndexHtml: {
        order: 'pre',
        handler(html, context) {
          return context.server
            ? shellWithPolicy(
                html,
                referrerPolicyFor(
                  new URL(context.originalUrl ?? '/', 'http://localhost')
                    .pathname,
                ),
              )
            : html
        },
      },
    },
  ],
  // Maps are uploaded to the error reporting provider; they are not
  // referenced from the bundles and the Go server does not serve them.
  build: {
    sourcemap: 'hidden',
    // Keep the shared React runtime out of the growing application chunk.
    rolldownOptions: {
      output: {
        codeSplitting: {
          groups: [
            {
              name: 'react',
              test: /node_modules\/(react|react-dom|scheduler)\//,
            },
          ],
        },
      },
    },
  },
  // Browser tests supply the API through Playwright and never edit the source.
  server:
    mode === 'browser-test'
      ? { watch: null, hmr: false }
      : {
          watch: { usePolling: true },
          proxy: { '/api': 'http://127.0.0.1:8000' },
        },
  test: {
    environment: 'jsdom',
    execArgv: ['--no-experimental-webstorage'],
    include: ['src/**/*.test.{ts,tsx}', 'tests/**/*.test.ts'],
    setupFiles: ['./tests/animation-event.ts', './tests/setup.ts'],
    restoreMocks: true,
  },
}))
