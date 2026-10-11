// jsdom lacks AnimationEvent, so React listens for the prefixed event name.
// This file runs before anything imports React, letting tests dispatch the
// standard event.
class TestAnimationEvent extends Event {
  readonly animationName: string
  constructor(type: string, init: AnimationEventInit = {}) {
    super(type, init)
    this.animationName = init.animationName ?? ''
  }
}
Object.defineProperty(window, 'AnimationEvent', { value: TestAnimationEvent })
