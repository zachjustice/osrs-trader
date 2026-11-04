package evaluate

// Deep copies of the evaluator's results. A shared Market Snapshot hands
// one scored set to many Accounts at once, each of which filters, caps and
// allocates its own copy; these are what make "its own copy" true. Every
// pointer, slice and Fill ladder is duplicated, and an absent value (a nil
// pointer or nil slice) stays absent, because several of them mean
// "unknown" rather than zero. clone_test.go populates every exported field
// reflectively, so a field added to one of these types without a matching
// line here fails that test instead of silently aliasing.

// Clone returns a copy of q that shares no memory with it.
func (q Quote) Clone() Quote {
	q.BuyWaitH = cloneFloat(q.BuyWaitH)
	q.RT = q.RT.Clone()
	q.Fill = q.Fill.Clone()
	q.FillH = cloneFloat(q.FillH)
	q.SellFill = q.SellFill.Clone()
	q.SellH = cloneFloat(q.SellH)
	q.Joint = q.Joint.Clone()
	// curves stays shared: both start populations are read-only once built.
	return q
}

// Clone returns a copy of e that shares no memory with it: its selected
// Quote (with both Fill ladders), its check table and every optional fact.
func (e Evaluation) Clone() Evaluation {
	e.HalfLifeH = cloneFloat(e.HalfLifeH)
	e.DriftPerHorizon = cloneFloat(e.DriftPerHorizon)
	if e.Best != nil {
		best := e.Best.Clone()
		e.Best = &best
	}
	if e.Checks != nil {
		checks := make([]Check, len(e.Checks))
		copy(checks, e.Checks)
		e.Checks = checks
	}
	e.LatestHigh = cloneInt(e.LatestHigh)
	e.LatestLow = cloneInt(e.LatestLow)
	if e.Alternatives != nil {
		set := e.Alternatives.Clone()
		e.Alternatives = &set
	}
	return e
}

// Clone returns a copy of s that shares no memory with it.
func (s AlternativeSet) Clone() AlternativeSet {
	if s.Priced != nil {
		priced := make([]Quote, len(s.Priced))
		for i, q := range s.Priced {
			priced[i] = q.Clone()
		}
		s.Priced = priced
	}
	s.Retained = cloneAlternatives(s.Retained)
	s.Dominated = cloneAlternatives(s.Dominated)
	s.Infeasible = cloneAlternatives(s.Infeasible)
	return s
}

func cloneAlternatives(as []Alternative) []Alternative {
	if as == nil {
		return nil
	}
	out := make([]Alternative, len(as))
	for i, a := range as {
		out[i] = Alternative{Quote: a.Quote.Clone()}
		if a.Checks != nil {
			out[i].Checks = append([]Check(nil), a.Checks...)
		}
	}
	return out
}

// Clone returns a copy of m that shares no memory with it, including its
// retained hourly measurements.
func (m PrefilterMeasurement) Clone() PrefilterMeasurement {
	if m.Hours != nil {
		hours := make([]HourMeasurement, len(m.Hours))
		copy(hours, m.Hours)
		m.Hours = hours
	}
	return m
}

func cloneFloat(p *float64) *float64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneInt(p *int64) *int64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}
