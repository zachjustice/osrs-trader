import type { ReactNode } from 'react'

export function Page({
  title,
  eyebrow,
  children,
  wide = false,
}: {
  title: string
  eyebrow?: string
  children: ReactNode
  wide?: boolean
}) {
  return (
    <section
      className={wide ? 'page page-wide' : 'page'}
      aria-labelledby="page-title"
    >
      {eyebrow && <p className="eyebrow">{eyebrow}</p>}
      <h1 id="page-title">{title}</h1>
      {children}
    </section>
  )
}
