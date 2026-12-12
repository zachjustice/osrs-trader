package main

// client.go is each simulated Account: its Browser, its two Linked devices
// and the Plugin requests the load profile sends. Each is a Test Account
// (`flip accounts create-test`); setup goes only through production routes
// -- sign-in, loopback PKCE Connect, detection -- with no
// seeded state.
//
// Against a local server each Account speaks from its own loopback source
// address when the host allows it, as 25 people on 25 connections would, so
// the per-address sign-in and authorize budgets pace setup no more than they
// would pace real use. A remote run comes from one address, and setup waits
// out those budgets.
//
// Every id an Account writes carries the run's id, because a remote run
// reuses the same Test Accounts and Characters each time.

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	pluginClientID = "flip-runelite"
	adviceGold     = 100_000_000
	adviceHorizon  = 480
	// boughtItem is the item each Account's first upload buys and sells, so
	// its last-buy read has a price to find.
	boughtItem = 555
)

// adviceBody is the Plugin's live game state. It stays fixed so each
// Account is served the same few ideas, as one person at one GE would be.
const adviceBody = `{"active_offers":[],"gold":100000000,"slots":8,"membership":"member","f2p_world":false}`

type device struct {
	mu        sync.Mutex
	access    string
	refresh   string
	expiresAt time.Time
}

type recommended struct {
	id   int64
	item map[string]any
}

type account struct {
	idx       int
	runID     string
	email     string
	source    net.IP
	userID    string
	character string
	browser   *http.Client
	plugin    *http.Client
	devices   [2]*device
	quotePool []int
	base      string

	seq      atomic.Int64
	mu       sync.Mutex
	lastRec  *recommended
	offer    string
	offerSeq int64
	// slots is the Offer the Account's Character holds in each GE Slot.
	slots [geSlots]*held
	// A lost upload response leaves this slot uncertain until /slots confirms
	// whether the server stored the new Offer.
	pending [geSlots]*pendingSlot
	// A slot change holds its slot until the server answers, so two buys
	// cannot arrive out of order and leave an older Offer occupying it.
	slotChanges [geSlots]sync.Mutex
}

// geSlots is a member Character's GE Slots.
const geSlots = 8

// held is an Offer in a slot and a state on its side, which its departure
// must carry.
type held struct{ uuid, state string }

type pendingSlot struct {
	prev *held
	uuid string
	seq  int64
}

// departedSeq is every departure's offer_seq: an Offer departs once, and
// its other Observations count up from 0.
const departedSeq = 1 << 40

// sourceAddresses returns one loopback source address per Account when the
// host routes 127.0.0.0/8 (Linux does by default), else 127.0.0.1 for all.
func sourceAddresses(n int) ([]net.IP, bool) {
	ips := make([]net.IP, n)
	distinct := true
	for i := range ips {
		ip := net.IPv4(127, 0, byte(1+(i+1)/250), byte(1+(i+1)%250))
		ln, err := net.Listen("tcp", net.JoinHostPort(ip.String(), "0"))
		if err != nil {
			distinct = false
			break
		}
		ln.Close()
		ips[i] = ip
	}
	if !distinct {
		for i := range ips {
			ips[i] = net.IPv4(127, 0, 0, 1)
		}
	}
	return ips, distinct
}

// newAccount builds one Account's clients. A nil source dials from the
// default route; nil roots trust the system's.
func newAccount(idx int, source net.IP, base string, roots *x509.CertPool, runID string) (*account, error) {
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	if source != nil {
		dialer.LocalAddr = &net.TCPAddr{IP: source}
	}
	transport := &http.Transport{
		DialContext:         dialer.DialContext,
		TLSClientConfig:     &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
		MaxIdleConns:        256,
		MaxIdleConnsPerHost: 64,
		IdleConnTimeout:     90 * time.Second,
	}
	jar, _ := cookiejar.New(nil)
	noRedirect := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	a := &account{
		idx:     idx,
		runID:   runID,
		source:  source,
		base:    base,
		browser: &http.Client{Timeout: 60 * time.Second, Transport: transport, Jar: jar, CheckRedirect: noRedirect},
		plugin:  &http.Client{Timeout: 60 * time.Second, Transport: transport, CheckRedirect: noRedirect},
	}
	return a, nil
}

type response struct {
	status int
	body   []byte
	header http.Header
}

// errorCode is the code a JSON API error body carries, "" for any other
// body.
func errorCode(body []byte) string {
	var e struct {
		Code string `json:"code"`
	}
	if json.Unmarshal(body, &e) != nil {
		return ""
	}
	return e.Code
}

func (a *account) do(client *http.Client, req *http.Request) (response, error) {
	resp, err := client.Do(req)
	if err != nil {
		return response{}, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	return response{status: resp.StatusCode, body: body, header: resp.Header}, err
}

// setupCall sends one setup request, waiting out 429 and 503 answers that
// carry Retry-After: setup is paced by the server's own budgets.
func (a *account) setupCall(build func() (*http.Request, *http.Client, error), want int) (response, error) {
	for attempt := 0; ; attempt++ {
		req, client, err := build()
		if err != nil {
			return response{}, err
		}
		r, err := a.do(client, req)
		if err != nil {
			return r, err
		}
		if (r.status == 429 || r.status == 503) && attempt < 20 {
			wait, _ := strconv.Atoi(r.header.Get("Retry-After"))
			time.Sleep(time.Duration(max(wait, 1)) * time.Second)
			continue
		}
		if r.status != want {
			return r, fmt.Errorf("%s %s = %d, want %d: %s", req.Method, req.URL.Path, r.status, want, r.body)
		}
		return r, nil
	}
}

func (a *account) browserJSON(method, path string, body any, want int) (response, error) {
	return a.setupCall(func() (*http.Request, *http.Client, error) {
		csrf, err := a.csrf()
		if err != nil {
			return nil, nil, err
		}
		var reader io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			reader = bytes.NewReader(b)
		}
		req, err := http.NewRequest(method, a.base+path, reader)
		if err != nil {
			return nil, nil, err
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set("X-CSRF-Token", csrf)
		req.Header.Set("Referer", a.base+"/")
		return req, a.browser, nil
	}, want)
}

func (a *account) csrf() (string, error) {
	req, _ := http.NewRequest(http.MethodGet, a.base+"/api/auth/csrf", nil)
	r, err := a.do(a.browser, req)
	if err != nil {
		return "", err
	}
	var body struct {
		Token string `json:"csrf_token"`
	}
	if err := json.Unmarshal(r.body, &body); err != nil || body.Token == "" {
		return "", fmt.Errorf("GET /api/auth/csrf = %d %s", r.status, r.body)
	}
	return body.Token, nil
}

// login signs the Account's Browser in.
func (a *account) login(c credential) error {
	a.email = c.Email
	if _, err := a.browserJSON(http.MethodPost, "/api/auth/login", map[string]string{"email": c.Email, "password": c.Password}, http.StatusOK); err != nil {
		return err
	}
	r, err := a.setupCall(func() (*http.Request, *http.Client, error) {
		req, err := http.NewRequest(http.MethodGet, a.base+"/api/me", nil)
		return req, a.browser, err
	}, http.StatusOK)
	if err != nil {
		return err
	}
	var me struct {
		User struct {
			UserID string `json:"user_id"`
		} `json:"user"`
	}
	if err := json.Unmarshal(r.body, &me); err != nil || me.User.UserID == "" {
		return fmt.Errorf("GET /api/me = %s", r.body)
	}
	if c.UserID != "" && me.User.UserID != c.UserID {
		return fmt.Errorf("%s signed in as Account %s, not %s", c.Email, me.User.UserID, c.UserID)
	}
	a.userID = me.User.UserID
	return nil
}

// signOutEverywhere ends every Browser and Plugin session the run opened, so
// reruns against the same Test Accounts never reach the session cap.
func (a *account) signOutEverywhere() error {
	_, err := a.browserJSON(http.MethodPost, "/api/me/sign-out-everywhere", nil, http.StatusNoContent)
	return err
}

// logout ends this Browser session alone, for the operator's own Account.
func (a *account) logout() error {
	_, err := a.browserJSON(http.MethodPost, "/api/auth/logout", nil, http.StatusNoContent)
	return err
}

// connect links device n through the loopback PKCE flow the Plugin uses.
// Nothing listens on the redirect URI: the code is read from the approval's
// redirect, as tools/qa/example.sh does.
func (a *account) connect(n int) error {
	verifier, state := randomToken(32), randomToken(16)
	sum := sha256.Sum256([]byte(verifier))
	redirect := fmt.Sprintf("http://127.0.0.1:%d/callback", 40000+a.idx*2+n)
	query := url.Values{
		"response_type": {"code"}, "client_id": {pluginClientID}, "redirect_uri": {redirect},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"},
		"state": {state}, "device_name": {fmt.Sprintf("RuneLite load %02d-%d", a.idx, n)},
	}
	r, err := a.setupCall(func() (*http.Request, *http.Client, error) {
		req, err := http.NewRequest(http.MethodGet, a.base+"/api/auth/authorize?"+query.Encode(), nil)
		if err == nil {
			req.Header.Set("Accept", "application/json")
		}
		return req, a.browser, err
	}, http.StatusOK)
	if err != nil {
		return err
	}
	var created struct {
		RequestID string `json:"request_id"`
	}
	if err := json.Unmarshal(r.body, &created); err != nil || created.RequestID == "" {
		return fmt.Errorf("GET /api/auth/authorize = %s", r.body)
	}
	r, err = a.browserJSON(http.MethodPost, "/api/auth/authorize/approve", map[string]string{"request_id": created.RequestID}, http.StatusSeeOther)
	if err != nil {
		return err
	}
	callback, err := url.Parse(r.header.Get("Location"))
	if err != nil || callback.Query().Get("state") != state || callback.Query().Get("code") == "" {
		return fmt.Errorf("approval redirected to %q", r.header.Get("Location"))
	}
	dev := &device{}
	if err := a.token(dev, url.Values{
		"grant_type": {"authorization_code"}, "client_id": {pluginClientID}, "code": {callback.Query().Get("code")},
		"redirect_uri": {redirect}, "code_verifier": {verifier},
	}); err != nil {
		return err
	}
	a.devices[n] = dev
	return nil
}

func (a *account) token(dev *device, form url.Values) error {
	r, err := a.setupCall(func() (*http.Request, *http.Client, error) {
		req, err := http.NewRequest(http.MethodPost, a.base+"/api/auth/token", strings.NewReader(form.Encode()))
		if err == nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		return req, a.plugin, err
	}, http.StatusOK)
	if err != nil {
		return err
	}
	var issued struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(r.body, &issued); err != nil || issued.AccessToken == "" {
		return fmt.Errorf("POST /api/auth/token = %s", r.body)
	}
	dev.access, dev.refresh = issued.AccessToken, issued.RefreshToken
	dev.expiresAt = time.Now().Add(time.Duration(issued.ExpiresIn) * time.Second)
	return nil
}

// bearer is the active device's access token, rotated as the Plugin does
// once it nears expiry; a run outlasts the token's hour.
func (a *account) bearer() (string, error) {
	dev := a.devices[0]
	dev.mu.Lock()
	defer dev.mu.Unlock()
	if time.Until(dev.expiresAt) < 5*time.Minute {
		if err := a.token(dev, url.Values{
			"grant_type": {"refresh_token"}, "client_id": {pluginClientID},
			"refresh_token": {dev.refresh}, "refresh_request_id": {randomToken(32)},
		}); err != nil {
			return "", fmt.Errorf("refresh the active device: %w", err)
		}
	}
	return dev.access, nil
}

// detect has the active device report its logged-in Character, which the
// Account's granted slot takes. The hash follows the Account, not its
// place in this run, so a rerun finds the Character it linked before.
func (a *account) detect() error {
	hash := 387_000_000 + int64(crc32.ChecksumIEEE([]byte(a.userID))%1_000_000)
	body := fmt.Sprintf(`{"account_hash":"%d","profile_type":"standard","display_name":"Load %02d","membership":"member"}`, hash, a.idx)
	r, err := a.pluginSetup(http.MethodPost, "/api/character-detections", body)
	if err != nil {
		return err
	}
	var detected struct {
		Outcome   string `json:"outcome"`
		Character struct {
			CharacterID string `json:"character_id"`
		} `json:"character"`
	}
	if err := json.Unmarshal(r.body, &detected); err != nil || detected.Outcome != "assigned" {
		return fmt.Errorf("detection = %s", r.body)
	}
	a.character = detected.Character.CharacterID
	return nil
}

// seedHistory uploads one completed buy and sell, the evidence a Plugin
// already holds when it starts.
func (a *account) seedHistory() error {
	parent := func(uuid string, isBuy bool, price, slot, at int64) map[string]any {
		return map[string]any{
			"uuid": uuid, "origin": "posted", "item_id": boughtItem, "item_name": "Water rune", "is_buy": isBuy,
			"price": price, "qty_filled": 100, "qty_total": 100, "slot": slot, "state": map[bool]string{true: "BOUGHT", false: "SOLD"}[isBuy],
			"posted_at_ms": at - 1, "completed_at_ms": at,
		}
	}
	now := time.Now().UnixMilli()
	buy, sell := a.id("seed-buy"), a.id("seed-sell")
	observations := append(a.occupy(0, held{buy, "BOUGHT"}, now-2000), a.occupy(1, held{sell, "SOLD"}, now-1000)...)
	observations = append(observations,
		observation(buy+"-filled", buy, 0, now-2000, 100, "BOUGHT", "terminal"),
		observation(sell+"-filled", sell, 0, now-1000, 100, "SOLD", "terminal"))
	batch := observationBatch(a.id("seed"), []map[string]any{parent(buy, true, 5, 0, now-2000), parent(sell, false, 7, 1, now-1000)}, observations...)
	_, err := a.pluginSetup(http.MethodPost, a.path("/offer-observations"), batch)
	return err
}

// reconcile reads which Offers the server believes hold each slot and
// departs all but the newest, as a Plugin does on game login. Production's
// reused Test Accounts carry Offers earlier harness versions stacked.
func (a *account) reconcile() error {
	r, err := a.setupCall(func() (*http.Request, *http.Client, error) {
		req, err := a.pluginRequest(http.MethodGet, a.path("/slots"), "")
		return req, a.plugin, err
	}, http.StatusOK)
	if err != nil {
		return err
	}
	var occupancy struct {
		Slots []struct {
			Slot   int `json:"slot"`
			Offers []struct {
				UUID  string `json:"uuid"`
				State string `json:"state"`
			} `json:"offers"`
		} `json:"slots"`
	}
	if err := json.Unmarshal(r.body, &occupancy); err != nil {
		return fmt.Errorf("GET /slots = %s", r.body)
	}
	now := time.Now().UnixMilli()
	var departures []map[string]any
	for _, s := range occupancy.Slots {
		if s.Slot < 0 || s.Slot >= geSlots || len(s.Offers) == 0 {
			continue
		}
		for _, o := range s.Offers[:len(s.Offers)-1] {
			departures = append(departures, a.departure(held{o.UUID, o.State}, now))
		}
		newest := s.Offers[len(s.Offers)-1]
		a.slots[s.Slot] = &held{newest.UUID, newest.State}
	}
	// A batch takes at most 5,000 Observations.
	for len(departures) > 0 {
		chunk := departures[:min(len(departures), 1000)]
		departures = departures[len(chunk):]
		if _, err := a.pluginSetup(http.MethodPost, a.path("/offer-observations"), observationBatch(a.id(fmt.Sprintf("reconcile-%d", a.seq.Add(1))), nil, chunk...)); err != nil {
			return err
		}
	}
	return nil
}

// occupy records o as slot's Offer and returns the departure of the Offer
// it replaces: a player collects or cancels a slot's Offer before placing
// another there.
func (a *account) occupy(slot int, o held, at int64) []map[string]any {
	a.mu.Lock()
	prev := a.slots[slot]
	a.slots[slot] = &o
	a.mu.Unlock()
	if prev == nil {
		return nil
	}
	return []map[string]any{a.departure(*prev, at)}
}

func (a *account) departure(o held, at int64) map[string]any {
	return map[string]any{
		"event_id": a.id(fmt.Sprintf("departed-%d", a.seq.Add(1))), "offer_uuid": o.uuid, "offer_seq": departedSeq,
		"observed_at_ms": at, "state": o.state, "kind": "departed",
	}
}

// resolvePendingSlot consults the server before another buy can depart an
// Offer whose upload may have committed despite losing its response.
// The caller holds this slot's slotChanges lock.
func (a *account) resolvePendingSlot(slot int) error {
	a.mu.Lock()
	pending := a.pending[slot]
	a.mu.Unlock()
	if pending == nil {
		return nil
	}
	req, err := a.pluginRequest(http.MethodGet, a.path("/slots"), "")
	if err != nil {
		return err
	}
	r, err := a.do(a.plugin, req)
	if err != nil {
		return err
	}
	if r.status != http.StatusOK {
		return fmt.Errorf("GET /slots = %d: %s", r.status, r.body)
	}
	var occupancy struct {
		Slots []struct {
			Slot   int `json:"slot"`
			Offers []struct {
				UUID string `json:"uuid"`
			} `json:"offers"`
		} `json:"slots"`
	}
	if err := json.Unmarshal(r.body, &occupancy); err != nil {
		return fmt.Errorf("GET /slots: %w", err)
	}
	for _, s := range occupancy.Slots {
		if s.Slot != slot {
			continue
		}
		committed := false
		for _, o := range s.Offers {
			committed = committed || o.UUID == pending.uuid
		}
		a.mu.Lock()
		if committed {
			if pending.seq > a.offerSeq {
				a.offer, a.offerSeq = pending.uuid, pending.seq
			}
		} else {
			a.slots[slot] = pending.prev
		}
		a.pending[slot] = nil
		a.mu.Unlock()
		return nil
	}
	return fmt.Errorf("GET /slots omitted slot %d", slot)
}

// age gives the Account the Offer history runs earlier load runs leave on
// production's reused Test Accounts, a day apart before now: per run, 22
// buys placed by slot changes, each departing its slot's previous Offer, a
// posted Observation each and a fill on every other one. A fresh Test
// Account hides any cost that grows with history.
func (a *account) age(runs int) error {
	for r := range runs {
		start := time.Now().Add(-time.Duration(runs-r) * 24 * time.Hour).UnixMilli()
		var offers, observations []map[string]any
		for n := range agedOffersPerRun {
			uuid := a.id(fmt.Sprintf("age-%d-offer-%d", r, n))
			at := start + int64(n)*150_000
			offers = append(offers, map[string]any{
				"uuid": uuid, "origin": "posted", "item_id": boughtItem, "item_name": "Water rune", "is_buy": true, "price": 10,
				"qty_filled": 0, "qty_total": 100, "slot": n % geSlots, "state": "BUYING", "posted_at_ms": at, "completed_at_ms": nil,
			})
			observations = append(observations, a.occupy(n%geSlots, held{uuid, "BUYING"}, at)...)
			observations = append(observations, observation(uuid+"-posted", uuid, 0, at, 0, "BUYING", "posted"))
			if n%2 == 0 {
				observations = append(observations, observation(uuid+"-fill", uuid, 1, at+300_000, int64(n), "BUYING", "fill_change"))
			}
		}
		batch := observationBatch(a.id(fmt.Sprintf("age-%d", r)), offers, observations...)
		if _, err := a.pluginSetup(http.MethodPost, a.path("/offer-observations"), batch); err != nil {
			return fmt.Errorf("age run %d: %w", r, err)
		}
	}
	return nil
}

// agedOffersPerRun is how many Offers one earlier load run leaves.
const agedOffersPerRun = 22

func (a *account) pluginSetup(method, path, body string) (response, error) {
	return a.setupCall(func() (*http.Request, *http.Client, error) {
		req, err := a.pluginRequest(method, path, body)
		return req, a.plugin, err
	}, http.StatusOK)
}

func (a *account) pluginRequest(method, path, body string) (*http.Request, error) {
	token, err := a.bearer()
	if err != nil {
		return nil, err
	}
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, a.base+path, reader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	return req, nil
}

func (a *account) path(suffix string) string { return "/api/characters/" + a.character + suffix }

// id is name made unique to this run.
func (a *account) id(name string) string { return "load-" + a.runID + "-" + name }

// request builds the Plugin request one planned event sends. What it
// actually sent is returned as its kind: a Decision with no advice yet to
// decide on asks for advice instead. settle takes the response's status, 0
// when none came.
func (a *account) request(e event) (req *http.Request, k kind, settle func(status int), err error) {
	req, k, settle, err = a.build(e)
	if settle == nil {
		settle = func(int) {}
	}
	return req, k, settle, err
}

func (a *account) build(e event) (*http.Request, kind, func(int), error) {
	n := a.seq.Add(1)
	k := e.Kind
	if k == kindDecision {
		a.mu.Lock()
		rec := a.lastRec
		a.mu.Unlock()
		if rec == nil {
			k = kindRecommend
		} else {
			item := rec.item
			body, _ := json.Marshal(map[string]any{
				"decision_id": a.id(fmt.Sprintf("decision-%d", n)), "recommendation_id": rec.id, "item_id": item["item_id"],
				"action": []string{"accept", "skip"}[n%2], "buy": item["buy"], "sell": item["sell"], "qty": item["qty"], "net_unit": item["net_unit"],
			})
			req, err := a.pluginRequest(http.MethodPost, a.path("/decisions"), string(body))
			return req, k, nil, err
		}
	}
	switch k {
	case kindRecommend:
		req, err := a.pluginRequest(http.MethodPost, a.path("/recommendations"), adviceBody)
		if err == nil {
			req.Header.Set("Idempotency-Key", newUUID())
		}
		return req, k, nil, err
	case kindQuote:
		req, err := a.pluginRequest(http.MethodGet, a.path(quotePath(a.quotePool[e.Item%len(a.quotePool)])), "")
		return req, k, nil, err
	case kindLastBuy:
		req, err := a.pluginRequest(http.MethodGet, a.path(fmt.Sprintf("/last-buy/%d", boughtItem)), "")
		return req, k, nil, err
	case kindSlots:
		req, err := a.pluginRequest(http.MethodGet, a.path("/slots"), "")
		return req, k, nil, err
	case kindTaxConfig:
		req, err := http.NewRequest(http.MethodGet, a.base+"/api/tax-config", nil)
		return req, k, nil, err
	case kindSlotChange:
		// A new buy departs the Offer the server holds in its slot.
		uuid := a.id(fmt.Sprintf("offer-%d", n))
		item := a.quotePool[int(n)%len(a.quotePool)]
		slot := int(n % geSlots)
		a.slotChanges[slot].Lock()
		if err := a.resolvePendingSlot(slot); err != nil {
			a.slotChanges[slot].Unlock()
			return nil, k, nil, err
		}
		now := time.Now().UnixMilli()
		a.mu.Lock()
		prev := a.slots[slot]
		a.mu.Unlock()
		var observations []map[string]any
		if prev != nil {
			observations = append(observations, a.departure(*prev, now))
		}
		observations = append(observations, observation(a.id(fmt.Sprintf("slot-%d-posted", n)), uuid, 0, now, 0, "BUYING", "posted"))
		body := observationBatch(a.id(fmt.Sprintf("slot-%d", n)), []map[string]any{{
			"uuid": uuid, "origin": "posted", "item_id": item, "item_name": "Item", "is_buy": true, "price": 10,
			"qty_filled": 0, "qty_total": 100, "slot": slot, "state": "BUYING", "posted_at_ms": now, "completed_at_ms": nil,
		}}, observations...)
		settle := func(status int) {
			defer a.slotChanges[slot].Unlock()
			a.mu.Lock()
			if status == http.StatusOK || status == 0 {
				a.slots[slot] = &held{uuid, "BUYING"}
				if status == http.StatusOK {
					if n > a.offerSeq {
						a.offer, a.offerSeq = uuid, n
					}
				} else {
					a.pending[slot] = &pendingSlot{prev: prev, uuid: uuid, seq: n}
				}
			}
			a.mu.Unlock()
		}
		req, err := a.pluginRequest(http.MethodPost, a.path("/offer-observations"), body)
		return req, k, settle, err
	case kindEvidence:
		// Each delivery sends a progress Observation for the newest buy, or
		// an empty batch when the Character has placed none yet.
		a.mu.Lock()
		offer := a.offer
		a.mu.Unlock()
		var obs []map[string]any
		if offer != "" {
			obs = append(obs, observation(a.id(fmt.Sprintf("evidence-%d", n)), offer, n, time.Now().UnixMilli(), n%100, "BUYING", "fill_change"))
		}
		req, err := a.pluginRequest(http.MethodPost, a.path("/offer-observations"), observationBatch(a.id(fmt.Sprintf("evidence-%d", n)), nil, obs...))
		return req, k, nil, err
	}
	return nil, k, nil, fmt.Errorf("unplanned kind %s", k)
}

// remember keeps the newest advice with an item, for the next Decision.
func (a *account) remember(body []byte) {
	var rec struct {
		RecommendationID int64            `json:"recommendation_id"`
		Items            []map[string]any `json:"items"`
	}
	if json.Unmarshal(body, &rec) != nil || len(rec.Items) == 0 {
		return
	}
	a.mu.Lock()
	a.lastRec = &recommended{id: rec.RecommendationID, item: rec.Items[0]}
	a.mu.Unlock()
}

func observation(eventID, uuid string, seq, observedAt, filled int64, state, kind string) map[string]any {
	return map[string]any{
		"event_id": eventID, "offer_uuid": uuid, "offer_seq": seq, "observed_at_ms": observedAt,
		"qty_filled": filled, "state": state, "kind": kind,
	}
}

func observationBatch(batchID string, parents []map[string]any, observations ...map[string]any) string {
	if parents == nil {
		parents = []map[string]any{}
	}
	if observations == nil {
		observations = []map[string]any{}
	}
	b, _ := json.Marshal(map[string]any{"batch_id": batchID, "sent_at_ms": time.Now().UnixMilli(), "offers": parents, "observations": observations})
	return string(b)
}

func randomToken(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func newUUID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}
