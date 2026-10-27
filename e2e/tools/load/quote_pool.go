package main

// quote_pool.go chooses the items each Account quotes. Quotes are meant to
// reach items outside the Market Snapshot, which the server evaluates on
// demand and meters per Account; the on-demand Quote probe needs one too.

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"time"
)

// localQuotePool splits the fake Wiki's items by what the first tick
// fetched. Every item it fetched is globally admitted, so a later fetch of
// one of those markers can only be a full pipeline; the others are quoted.
func localQuotePool(w *shiftedWiki) (pool []int, markers map[int]bool, onDemand bool) {
	admitted := w.timeseriesItemsSince(time.Time{})
	var marked []int
	for _, id := range w.itemIDs {
		if admitted[id] {
			marked = append(marked, id)
		} else {
			pool = append(pool, id)
		}
	}
	onDemand = len(pool) > 0
	if len(pool) == 0 && len(marked) > 1 {
		pool, marked = marked[1:], marked[:1]
	}
	if len(pool) == 0 {
		pool, marked = slices.Clone(w.itemIDs), nil
	}
	markers = map[int]bool{}
	for _, id := range marked {
		markers[id] = true
	}
	return pool, markers, onDemand
}

// capturedItemIDs are the real item ids the fake Wiki's capture holds, the
// remote run's candidates.
func capturedItemIDs(root string) ([]int, error) {
	var meta struct {
		ItemIDs []int `json:"item_ids"`
	}
	if err := readJSON(filepath.Join(root, "e2e", "testdata", "wiki", "meta.json"), &meta); err != nil {
		return nil, err
	}
	return meta.ItemIDs, nil
}

// classifyQuoteItems quotes each candidate once, spread over the Accounts so
// no one Account's on-demand allowance is spent before the load, and keeps
// the items the Snapshot does not hold. A Snapshot item's Quote carries the
// Snapshot's own generation time, which every Recommendation also carries;
// an on-demand item's carries the moment it was scored alone. A pass takes
// seconds and a tick interval minutes, so at most one tick lands inside it,
// and an item held under either generation read around the pass is held.
// A pass stops at limit on-demand items, each of which cost the host a real
// Wiki fetch. Without one the pool is the Snapshot's, and onDemand is false.
func classifyQuoteItems(accounts []*account, candidates []int, limit int) (pool []int, onDemand bool, err error) {
	before, err := snapshotGeneratedAt(accounts[0])
	if err != nil {
		return nil, false, err
	}
	type quoted struct {
		item int
		at   int64
	}
	var all []quoted
	unheld := 0
	for i, item := range candidates {
		if unheld == limit {
			break
		}
		at, known, err := quoteGeneratedAt(accounts[i%len(accounts)], item)
		switch {
		case err != nil:
			return nil, false, err
		case !known:
			continue
		case at != before:
			// Counted against the older generation alone, so a tick can only
			// end the pass early, never quote past the limit.
			unheld++
		}
		all = append(all, quoted{item, at})
	}
	after, err := snapshotGeneratedAt(accounts[0])
	if err != nil {
		return nil, false, err
	}
	var held, scored []int
	for _, q := range all {
		if q.at == before || q.at == after {
			held = append(held, q.item)
		} else {
			scored = append(scored, q.item)
		}
	}
	if len(scored) > 0 {
		return scored, true, nil
	}
	if len(held) > 0 {
		return held[:min(len(held), limit)], false, nil
	}
	return nil, false, errors.New("no candidate item could be quoted")
}

func snapshotGeneratedAt(a *account) (int64, error) {
	r, err := a.setupCall(func() (*http.Request, *http.Client, error) {
		req, err := a.pluginRequest(http.MethodPost, a.path("/recommendations"), adviceBody)
		if err == nil {
			req.Header.Set("Idempotency-Key", newUUID())
		}
		return req, a.plugin, err
	}, http.StatusOK)
	if err != nil {
		return 0, err
	}
	return generatedAt(r.body)
}

// quoteGeneratedAt is false for an item the market does not list.
func quoteGeneratedAt(a *account, item int) (int64, bool, error) {
	r, err := a.setupCall(func() (*http.Request, *http.Client, error) {
		req, err := a.pluginRequest(http.MethodGet, a.path(quotePath(item)), "")
		return req, a.plugin, err
	}, http.StatusOK)
	if r.status == http.StatusNotFound {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	at, err := generatedAt(r.body)
	return at, err == nil, err
}

func generatedAt(body []byte) (int64, error) {
	var v struct {
		ScoreGeneratedAtMs int64 `json:"score_generated_at_ms"`
	}
	if err := json.Unmarshal(body, &v); err != nil || v.ScoreGeneratedAtMs == 0 {
		return 0, fmt.Errorf("no score_generated_at_ms in %s", body)
	}
	return v.ScoreGeneratedAtMs, nil
}

// quotePath is the Plugin's Quote for item under the fixed advice state.
func quotePath(item int) string {
	q := url.Values{"horizon": {strconv.Itoa(adviceHorizon)}, "gold": {strconv.Itoa(adviceGold)}, "slots": {"8"},
		"active_offers": {"[]"}, "membership": {"member"}, "f2p_world": {"false"}}
	return fmt.Sprintf("/quote/%d?%s", item, q.Encode())
}
