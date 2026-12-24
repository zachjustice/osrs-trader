import { PolicyLinks } from '../../ui/PolicyLinks'
import type { ReactNode } from 'react'
import { OpportunityShowcase } from './OpportunityShowcase'

const supportAddress = 'contact@zachjustice.dev'

const steps = [
  {
    title: 'Find your next item',
    body: 'The Plugin’s Sidebar suggests an item with its buy price, sell price and quantity. Skip moves on to the next suggestion.',
  },
  {
    title: 'Keep the numbers beside you',
    body: 'A trade card sits next to the Grand Exchange, and your sell offers are highlighted against break-even.',
  },
  {
    title: 'See what you kept',
    body: 'The Stats card totals profit, flips and return for the flips you have finished.',
  },
]

const questions: { id?: string; question: string; answer: ReactNode }[] = [
  {
    question: 'Does QFA place offers for me?',
    answer:
      'No. Every offer is yours to place. The Plugin never opens, fills or confirms a Grand Exchange box by itself; any hotkey you set acts only when you press it.',
  },
  {
    question: 'Are the example opportunities live prices?',
    answer:
      'No. They are hardcoded examples with made-up price history. They are not quotes, personal recommendations, results anyone achieved or a promise of future returns.',
  },
  {
    question: 'Can I install it from the RuneLite Plugin Hub?',
    answer:
      'Not at the moment. No Plugin Hub listing or official download has been confirmed, so this page links to neither. See the installation section for how it is installed today.',
  },
  {
    question: 'Does it work on mobile?',
    answer:
      'No. RuneLite plugins run only in the RuneLite desktop client, not on mobile.',
  },
  {
    id: 'support',
    question: 'Where do I get support?',
    answer: (
      <>
        Email <a href={'mailto:' + supportAddress}>{supportAddress}</a>. A
        person reads and answers each message, so replies are not instant. If
        you forgot your password, <a href="/forgot-password">reset it</a>{' '}
        yourself instead. Never send your password, a link from one of our
        emails, a browser cookie or a file from the Plugin.
      </>
    ),
  },
  {
    id: 'account-requests',
    question: 'How do I delete my Account or get a copy of my data?',
    answer: (
      <>
        <p>
          Email <a href={'mailto:' + supportAddress}>{supportAddress}</a> from
          the email address registered to your Account and say whether you want
          the Account deleted or a full export of your personal data. Requests
          are handled by hand and take time. We may ask you to confirm that you
          own the Account before we change or send anything.
        </p>
        <p>
          Deleting your Account ends any remaining Paid access, and any
          recurring Subscription is canceled as part of the deletion.
        </p>
        <p>
          Deletion removes your data from our server, not from your computer. A
          copy of your data you already received stays wherever you saved it, so
          delete it yourself. The RuneLite Plugin keeps its files in the{' '}
          <code className="break-all">
            .runelite/plugin-data/quality-flipping-algorithm
          </code>{' '}
          folder in your home folder: <code>connections</code> holds its saved
          sign-in and <code>offers</code> holds locally recorded Offer data,
          including saved snapshots and observations awaiting upload. To remove
          them, close RuneLite and delete only the{' '}
          <code className="break-all">quality-flipping-algorithm</code> folder.
          Earlier development builds kept a separate <code>flip-copilot</code>{' '}
          folder under the same parent. Remove it only if you also want to erase
          those files. Deleting a folder also removes the Plugin files of any
          other QFA Account on that computer.
        </p>
        <p>
          Copies of our database made before your deletion, such as the backup
          taken before each database upgrade, are not erased immediately. They
          have no automatic expiry yet, and are kept until we remove them.
        </p>
      </>
    ),
  },
  {
    question: 'Is QFA affiliated with Jagex or RuneLite?',
    answer:
      'No. Old School RuneScape and its item artwork belong to Jagex, and RuneLite is a separate project.',
  },
]

export function Home() {
  return (
    <div className="home">
      <section className="hero" aria-labelledby="home-title">
        <div className="hero-copy">
          <p className="eyebrow">
            Quality Flipping Algorithm (QFA) for RuneLite
          </p>
          <h1 id="home-title">
            Your next <em>good flip.</em>
          </h1>
          <p className="text-muted">
            $1 a month or 100 free recommendations a week. Get prices and
            quantities beside your Grand Exchange offers.
          </p>
        </div>
        <OpportunityShowcase />
        <div className="hero-cta">
          <div className="flex flex-wrap items-center gap-x-6 gap-y-3">
            <a className="button button-primary" href="#install">
              Install the Plugin
              <span aria-hidden="true">&nbsp;↓</span>
            </a>
            <a href="#pricing">See membership pricing</a>
          </div>
          <p className="text-muted text-sm m-0">
            Find a flip. Place your offer yourself. Carry on playing.
          </p>
        </div>
      </section>

      <section
        className="home-section split"
        id="how"
        aria-labelledby="how-title"
      >
        <div className="grid grid-cols-[minmax(0,1fr)] gap-4 content-start">
          <p className="eyebrow">MADE FOR YOUR GE SESSION</p>
          <h2 id="how-title">
            A plan in RuneLite. <em>The offers are yours.</em>
          </h2>
          <p className="text-muted">
            QFA never plays for you. It does not open, fill or confirm a Grand
            Exchange offer on its own, so you choose, set up and confirm each
            one. The Plugin acts only when you press a hotkey or button.
          </p>
        </div>
        <ol className="steps">
          {steps.map((step, index) => (
            <li key={step.title}>
              <span className="numeric text-muted text-xs" aria-hidden="true">
                0{index + 1}
              </span>
              <div>
                <h3>{step.title}</h3>
                <p className="text-muted text-sm m-0">{step.body}</p>
              </div>
            </li>
          ))}
        </ol>
      </section>

      <section
        className="home-section install-panel"
        id="install"
        aria-labelledby="install-title"
      >
        <p className="eyebrow">YOUR NEXT SESSION</p>
        <h2 id="install-title">Install the Plugin</h2>
        <div className="notice">
          <strong>No official download yet.</strong> The Plugin, QFA, is not
          listed on the RuneLite Plugin Hub and has no confirmed public release,
          so there is no install link here. One will be added when an official
          distribution is confirmed.
        </div>
        <p>
          Before setup, review the <PolicyLinks />. Page charts contact the OSRS
          Wiki by default. Your server sees your IP address when the Plugin
          checks tax rules, even before you connect.
        </p>
        <h3>How it is installed today</h3>
        <ol className="list-decimal pl-6 grid gap-2 text-sm">
          <li>
            Use the RuneLite desktop client. Plugins do not run on mobile.
          </li>
          <li>
            Build the Plugin from its source and load it into RuneLite as an
            external plugin. This is a developer-style setup, so only load a
            build from someone you trust.
          </li>
          <li>
            In the Plugin’s settings, set <b>Server address</b> to{' '}
            <code className="break-all">{window.location.origin}</code>.
          </li>
          <li>
            In the Sidebar, choose <b>Connect</b>, sign in here and approve the
            device.
          </li>
        </ol>
      </section>

      <section
        className="home-section split"
        id="pricing"
        aria-labelledby="pricing-title"
      >
        <div className="grid grid-cols-[minmax(0,1fr)] gap-4 content-start">
          <p className="eyebrow">MEMBERSHIP</p>
          <h2 id="pricing-title">Membership</h2>
        </div>
        <div className="grid gap-4">
          <p className="m-0 text-lg">
            One character gets 100 free recommendations per week.
          </p>
          <p className="m-0">
            Only buy offers based on a recommendation count. Browsing and
            skipping are free.
          </p>
          <p className="m-0 text-lg">
            Unlimited recommendations for one character cost $1 a month or $10 a
            year.
          </p>
          <p className="m-0 text-muted text-sm">
            Each extra $1 a month or $10 a year adds two characters, up to
            seven. Paid membership replaces the free slot.
          </p>
          <div className="flex flex-wrap items-center gap-3">
            <a className="button button-primary" href="/billing">
              Choose membership
            </a>
          </div>
        </div>
      </section>

      <section className="home-section" id="help" aria-labelledby="help-title">
        <p className="eyebrow">QUESTIONS</p>
        <h2 id="help-title">Help</h2>
        <dl className="help-list">
          {questions.map((item) => (
            <div key={item.question} id={item.id}>
              <dt>{item.question}</dt>
              <dd>{item.answer}</dd>
            </div>
          ))}
        </dl>
      </section>
    </div>
  )
}
