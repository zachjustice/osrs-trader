import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'

const prototype = import.meta.env.DEV && import.meta.env.MODE === 'prototype'
let App
if (prototype) {
  App = (await import('./pages/history-prototype/HistoryPrototype.jsx')).default
} else {
  await import('./index.css')
  App = (await import('./App.jsx')).default
}

createRoot(document.getElementById('root')).render(
  <StrictMode>
    <App />
  </StrictMode>,
)
