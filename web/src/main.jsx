import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
const prototype = import.meta.env.DEV && import.meta.env.MODE === 'prototype'
const { default: App } = prototype
  ? await import('./pages/landing-prototype/LandingPrototype.jsx')
  : await import('./App.jsx')
if (!prototype) await import('./index.css')

createRoot(document.getElementById('root')).render(
  <StrictMode>
    <App />
  </StrictMode>,
)
