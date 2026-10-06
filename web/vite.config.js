import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'

// https://vite.dev/config/
export default defineConfig({
  plugins: [react()],
  server: {
    // The built shell states this policy before anything it loads (issue
    // #194); in development Vite injects its own scripts ahead of the
    // shell's <meta>, so the dev server sends the policy as a header too.
    headers: { 'Referrer-Policy': 'no-referrer' },
    proxy: {
      '/api': 'http://127.0.0.1:8000',
    },
  },
})
