import { useState, useSyncExternalStore } from 'react'
import type { AnimationEvent, FocusEvent, PointerEvent } from 'react'
import { Button } from '../../ui/Button'
import { PriceChart } from './PriceChart'
import {
  formatGp,
  geTax,
  opportunities,
  potentialProfit,
} from './opportunities'
import type { Opportunity } from './opportunities'

const REDUCED_MOTION = '(prefers-reduced-motion: reduce)'
const COUNTDOWN = 'slide-countdown'

function subscribeMotion(notify: () => void) {
  const query = matchMedia(REDUCED_MOTION)
  query.addEventListener('change', notify)
  return () => query.removeEventListener('change', notify)
}
function subscribeVisibility(notify: () => void) {
  document.addEventListener('visibilitychange', notify)
  return () => document.removeEventListener('visibilitychange', notify)
}
const prefersReducedMotion = () => matchMedia(REDUCED_MOTION).matches
const tabHidden = () => document.hidden

function Icon({ item }: { item: Opportunity }) {
  return (
    <span className="item-icon">
      <img src={item.image} alt="" width="36" height="32" />
    </span>
  )
}

function Figures({ item }: { item: Opportunity }) {
  return (
    <dl className="figures numeric">
      <div>
        <dt>Buy at</dt>
        <dd>
          {formatGp(item.buy)} <small>gp</small>
        </dd>
      </div>
      <div>
        <dt>Sell at</dt>
        <dd>
          {formatGp(item.sell)} <small>gp</small>
        </dd>
      </div>
      <div>
        <dt>Quantity</dt>
        <dd>{formatGp(item.quantity)}</dd>
      </div>
    </dl>
  )
}

// A carousel without effects: the progress bar's CSS animation is the seven
// second clock, so every pause cause is a paused animation and its end event
// advances the slide. Reduced motion renders no clock at all.
export function OpportunityShowcase() {
  const [selected, setSelected] = useState(0)
  const [paused, setPaused] = useState(false)
  const [hovered, setHovered] = useState(false)
  const [focused, setFocused] = useState(false)
  const hidden = useSyncExternalStore(
    subscribeVisibility,
    tabHidden,
    () => false,
  )
  const reduced = useSyncExternalStore(
    subscribeMotion,
    prefersReducedMotion,
    () => false,
  )
  const playing = !paused && !hovered && !focused && !hidden
  const item = opportunities[selected] ?? opportunities[0]
  if (!item) return null

  function advance(event: AnimationEvent<HTMLSpanElement>) {
    if (event.animationName !== COUNTDOWN || reduced) return
    setSelected((index) => (index + 1) % opportunities.length)
  }
  function enter(event: PointerEvent<HTMLElement>) {
    if (event.pointerType === 'mouse') setHovered(true)
  }
  function leave(event: FocusEvent<HTMLElement>) {
    if (!event.currentTarget.contains(event.relatedTarget)) setFocused(false)
  }

  return (
    <article
      className="spotlight"
      aria-label="Example flip opportunities"
      aria-roledescription="carousel"
      onPointerEnter={enter}
      onPointerLeave={() => setHovered(false)}
      onFocusCapture={() => setFocused(true)}
      onBlurCapture={leave}
    >
      <div className="flex items-center justify-between text-xs text-muted">
        <span className="sample-label">MOCK OPPORTUNITY</span>
        <span className="numeric">
          {selected + 1} / {opportunities.length}
        </span>
      </div>
      <div
        key={item.id}
        className="opportunity-slide"
        role="group"
        aria-roledescription="slide"
        aria-label={`${selected + 1} of ${opportunities.length}: ${item.name}`}
        aria-live="off"
      >
        <div className="opportunity-summary">
          <div className="spotlight-item">
            <Icon item={item} />
            <span>{item.category}</span>
            <h2>{item.name}</h2>
          </div>
          <div className="spotlight-profit">
            <span>Potential profit after GE tax</span>
            <strong className="numeric">
              +{formatGp(potentialProfit(item))}
              <small> gp</small>
            </strong>
          </div>
          <Figures item={item} />
          <p className="text-xs text-muted mt-3 numeric">
            Buy cost {formatGp(item.buy * item.quantity)} gp · GE tax{' '}
            {formatGp(geTax(item.sell) * item.quantity)} gp
          </p>
        </div>
        <PriceChart item={item} />
      </div>
      <div className="carousel-controls">
        <div
          role="group"
          aria-label="Choose example item"
          className="item-picker"
        >
          {opportunities.map((choice, index) => (
            <button
              key={choice.id}
              type="button"
              aria-label={choice.name}
              aria-pressed={index === selected}
              onClick={() => setSelected(index)}
            >
              <Icon item={choice} />
            </button>
          ))}
        </div>
        {reduced ? (
          <p className="text-xs text-muted m-0">Automatic rotation is off</p>
        ) : (
          <Button
            variant="secondary"
            aria-label={
              paused ? 'Resume automatic slides' : 'Pause automatic slides'
            }
            onClick={() => setPaused((value) => !value)}
          >
            {paused ? 'Resume' : 'Pause'}
          </Button>
        )}
      </div>
      {!reduced && (
        <div className="slide-progress" aria-hidden="true">
          <span
            key={item.id}
            data-testid="slide-clock"
            data-playing={playing}
            onAnimationEnd={advance}
          />
        </div>
      )}
      <p className="text-xs text-muted mt-3 mb-0">
        Hardcoded example, not a live quote. Potential profit assumes all{' '}
        {formatGp(item.quantity)} buy at {formatGp(item.buy)} gp and sell at{' '}
        {formatGp(item.sell)} gp; real offers may not fill. Illustrative hold:{' '}
        {item.hold}.
      </p>
    </article>
  )
}
