import { Button } from '../../ui/Button'
import { OpportunityShowcase } from './OpportunityShowcase'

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

const questions = [
  {
    question: 'Does flip place offers for me?',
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
    question: 'Where do I get support?',
    answer:
      'No support contact has been published yet. It will be listed here once there is one.',
  },
  {
    question: 'Is flip affiliated with Jagex or RuneLite?',
    answer:
      'No. Old School RuneScape and its item artwork belong to Jagex, and RuneLite is a separate project.',
  },
]

export function Home() {
  return (
    <div className="home">
      <section className="hero" aria-labelledby="home-title">
        <div className="hero-copy">
          <p className="eyebrow">FLIP FOR RUNELITE</p>
          <h1 id="home-title">
            Your next <em>good flip.</em>
          </h1>
          <p className="text-muted">
            Start with one opportunity. Keep the plan right beside your Grand
            Exchange offers.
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
            flip never plays for you. It does not open, fill or confirm a Grand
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
          <strong>No official download yet.</strong> The Plugin, Flip Copilot,
          is not listed on the RuneLite Plugin Hub and has no confirmed public
          release, so there is no install link here. One will be added when an
          official distribution is confirmed.
        </div>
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
            In the Plugin’s settings, set <b>Server address</b> to the address
            of this site.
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
          <p className="m-0 text-lg">Paid memberships aren't available yet.</p>
          <p className="m-0 text-muted text-sm">
            No price, terms or included features have been set, and nothing on
            this page can be purchased.
          </p>
          <div className="flex flex-wrap items-center gap-3">
            <Button
              disabled
              variant="secondary"
              aria-describedby="membership-later"
            >
              Get membership
            </Button>
            <span id="membership-later" className="text-sm text-muted">
              Coming later
            </span>
          </div>
        </div>
      </section>

      <section className="home-section" id="help" aria-labelledby="help-title">
        <p className="eyebrow">QUESTIONS</p>
        <h2 id="help-title">Help</h2>
        <dl className="help-list">
          {questions.map((item) => (
            <div key={item.question}>
              <dt>{item.question}</dt>
              <dd>{item.answer}</dd>
            </div>
          ))}
        </dl>
      </section>
    </div>
  )
}
