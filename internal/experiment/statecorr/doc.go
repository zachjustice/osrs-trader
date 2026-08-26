// Package statecorr holds the state-conditional probability correction
// experiment (plans/state-correction.md, result in
// plans/state-correction-log.md). It is EXPERIMENT-ONLY: nothing in the
// shipped `flip` command imports it, and nothing here may be imported by
// internal/evaluate.
//
// The experiment tested whether a small correction, applied on top of the
// existing fill probabilities and conditioned on the market state at quote
// time, improves realized gp/slot-hr. The level model -- cleanLevel over
// the q-grid -- was untouched. It FAILED four of its five pre-registered
// criteria and was not integrated; the package is retained as the evidence
// for that result, and because its calibration finding (the control's
// P(sell|buy) is badly overconfident) is real and still unaddressed.
//
// The shared machinery -- building the panel, splitting it, simulating an
// arm, scoring calibration -- lives in internal/experiment/panel. What is
// here is only what is specific to this experiment: the Correction itself
// and the numerics it needs.
//
// Those numerics (IRLS logistic regression, pool-adjacent-violators
// isotonic regression, ridge, quantile bucketing) are hand-written for the
// same reason the rest of the repo's numerics are: root CLAUDE.md forbids
// adding a dependency to avoid writing them. They carry hermetic unit
// tests that run in the ordinary suite, because an experiment whose solver
// is wrong produces a confident wrong answer.
package statecorr
