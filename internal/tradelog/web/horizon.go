package web

import "github.com/zachjustice/quality-flipping-algorithm/internal/config"

// horizonTiers is the server's configured trade_horizon_minutes.
func (s *Server) horizonTiers() []int {
	if s.cfg != nil {
		return s.cfg.TradeHorizonMinutes
	}
	return config.Default().TradeHorizonMinutes
}

// resolveHorizon uses the operator default when the request omits a tier.
func (s *Server) resolveHorizon(requested *int) int {
	if requested != nil {
		return *requested
	}
	if s.cfg != nil {
		return s.cfg.DefaultTradeHorizonMinutes
	}
	return config.Default().DefaultTradeHorizonMinutes
}
