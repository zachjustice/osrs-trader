import { Component } from 'react'
import type { ReactNode } from 'react'
import { Button } from '../ui/Button'
import { Page } from '../ui/Page'
import { Notice } from '../ui/Notice'

export function Recovery({ retry }: { retry: () => void }) {
  return (
    <main id="main" className="site-main min-h-dvh">
      <Page title="Let’s try that again">
        <Notice tone="error" focusOnMount>
          This page could not be displayed. Your saved records are still on the
          server.
        </Notice>
        <div className="page-actions">
          <Button onClick={retry}>Try again</Button>
          <Button variant="secondary" onClick={() => window.location.reload()}>
            Reload page
          </Button>
          <a href="/" referrerPolicy="no-referrer">
            Home
          </a>
        </div>
      </Page>
    </main>
  )
}
export class RecoveryBoundary extends Component<
  { children: ReactNode; retry: () => void },
  { failed: boolean }
> {
  state = { failed: false }
  static getDerivedStateFromError() {
    return { failed: true }
  }
  render() {
    return this.state.failed ? (
      <Recovery
        retry={() => {
          this.props.retry()
          this.setState({ failed: false })
        }}
      />
    ) : (
      this.props.children
    )
  }
}
