import './App.css'

const pages = {
  '/': {
    eyebrow: 'Verified trading access',
    title: 'Trading workspace',
    detail: 'Research and manual Grand Exchange offer tools will open here.',
  },
  '/login': {
    eyebrow: 'Browser access',
    title: 'Return to the exchange desk',
    detail: 'Secure browser access starts here.',
  },
  '/account': {
    eyebrow: 'Browser account',
    title: 'Account settings',
    detail: 'Profile and account controls will open here.',
  },
  '/account/sessions': {
    eyebrow: 'Browser account',
    title: 'Session security',
    detail: 'Active browser session controls will open here.',
  },
}

function App() {
  const page = pages[window.location.pathname] ?? pages['/']

  return (
    <main className="shell">
      <header className="masthead">
        <a className="wordmark" href="/" aria-label="Flip trading workspace">
          <span className="wordmark-mark" aria-hidden="true"><b>F</b></span>
          <span>
            <strong>flip</strong>
            <small>Grand Exchange research</small>
          </span>
        </a>
        <span className="build-label">Operator console</span>
      </header>

      <section className="shell-body" aria-labelledby="page-title">
        <p className="eyebrow">{page.eyebrow}</p>
        <h1 id="page-title">{page.title}</h1>
        <p className="detail">{page.detail}</p>
        <div className="rule" aria-hidden="true"><span /></div>
        <p className="notice">Interface shell · no personal data loaded</p>
      </section>

      <footer>
        <span>Manual offers only</span>
        <span aria-hidden="true">•</span>
        <span>No automated play</span>
      </footer>
    </main>
  )
}

export default App
