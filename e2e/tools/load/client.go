package main

// client.go is each simulated Account: its Browser, its two Linked devices
// and the Plugin requests the load profiles send. Setup goes only through
// production routes -- registration, the mailed link, sign-in, loopback PKCE
// Connect, detection -- with no seeded identity.
//
// Each Account speaks from its own loopback source address when the host
// allows it, as 25 people on 25 connections would. That is also what makes
// setup possible at all: registration mail is budgeted at three per hour per
// client address.

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	loadPassword   = "correct horse battery staple"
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
	email     string
	source    net.IP
	userID    string
	character string
	browser   *http.Client
	plugin    *http.Client
	devices   [2]*device
	quotePool []int
	base      string

	seq     atomic.Int64
	mu      sync.Mutex
	lastRec *recommended
	offer   string
}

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

func newAccount(idx int, source net.IP, base, certFile string, runID string) (*account, error) {
	pem, err := os.ReadFile(certFile)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("%s holds no certificate", certFile)
	}
	dialer := &net.Dialer{LocalAddr: &net.TCPAddr{IP: source}, Timeout: 10 * time.Second}
	transport := &http.Transport{
		DialContext:         dialer.DialContext,
		TLSClientConfig:     &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
		MaxIdleConns:        256,
		MaxIdleConnsPerHost: 64,
		IdleConnTimeout:     90 * time.Second,
	}
	jar, _ := cookiejar.New(nil)
	noRedirect := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	a := &account{
		idx:     idx,
		email:   fmt.Sprintf("load-%s-%02d@example.com", runID, idx),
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
		b, _ := json.Marshal(body)
		req, err := http.NewRequest(method, a.base+path, bytes.NewReader(b))
		if err != nil {
			return nil, nil, err
		}
		req.Header.Set("Content-Type", "application/json")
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

// register creates and verifies the Account through its mailed link, then
// signs its Browser in.
func (a *account) register(d *deployment) error {
	if _, err := a.browserJSON(http.MethodPost, "/api/auth/register",
		map[string]string{"email": a.email, "password": loadPassword, "display_name": fmt.Sprintf("Load %02d", a.idx)}, http.StatusAccepted); err != nil {
		return err
	}
	link, err := d.waitForLink(a.email, 2*time.Minute)
	if err != nil {
		return err
	}
	_, token, ok := strings.Cut(link, "#")
	if !ok {
		return fmt.Errorf("verification link %q carries no token", link)
	}
	if _, err := a.browserJSON(http.MethodPost, "/api/auth/email/verify", map[string]string{"token": token}, http.StatusOK); err != nil {
		return err
	}
	if _, err := a.browserJSON(http.MethodPost, "/api/auth/login", map[string]string{"email": a.email, "password": loadPassword}, http.StatusOK); err != nil {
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
	a.userID = me.User.UserID
	return nil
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
// Account's free slot takes.
func (a *account) detect() error {
	body := fmt.Sprintf(`{"account_hash":"%d","profile_type":"standard","display_name":"Load %02d","membership":"member"}`, 387_000_000+a.idx, a.idx)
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
	batch := observationBatch("seed", []map[string]any{parent("seed-buy", true, 5, 0, now-2000), parent("seed-sell", false, 7, 1, now-1000)},
		observation("seed-buy-filled", "seed-buy", 0, now-2000, 100, "BOUGHT", "terminal"),
		observation("seed-sell-filled", "seed-sell", 0, now-1000, 100, "SOLD", "terminal"))
	_, err := a.pluginSetup(http.MethodPost, a.path("/offer-observations"), batch)
	return err
}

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

// request builds the Plugin request one planned event sends. What it
// actually sent is returned as its kind: a Decision with no advice yet to
// decide on asks for advice instead.
func (a *account) request(e event) (*http.Request, kind, error) {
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
				"decision_id": fmt.Sprintf("load-%d", n), "recommendation_id": rec.id, "item_id": item["item_id"],
				"action": []string{"accept", "skip"}[n%2], "buy": item["buy"], "sell": item["sell"], "qty": item["qty"], "net_unit": item["net_unit"],
			})
			req, err := a.pluginRequest(http.MethodPost, a.path("/decisions"), string(body))
			return req, k, err
		}
	}
	switch k {
	case kindRecommend:
		req, err := a.pluginRequest(http.MethodPost, a.path("/recommendations"), adviceBody)
		if err == nil {
			req.Header.Set("Idempotency-Key", newUUID())
		}
		return req, k, err
	case kindQuote:
		item := a.quotePool[e.Item%len(a.quotePool)]
		q := url.Values{"horizon": {strconv.Itoa(adviceHorizon)}, "gold": {strconv.Itoa(adviceGold)}, "slots": {"8"},
			"active_offers": {"[]"}, "membership": {"member"}, "f2p_world": {"false"}}
		req, err := a.pluginRequest(http.MethodGet, a.path(fmt.Sprintf("/quote/%d?%s", item, q.Encode())), "")
		return req, k, err
	case kindLastBuy:
		req, err := a.pluginRequest(http.MethodGet, a.path(fmt.Sprintf("/last-buy/%d", boughtItem)), "")
		return req, k, err
	case kindSlots:
		req, err := a.pluginRequest(http.MethodGet, a.path("/slots"), "")
		return req, k, err
	case kindTaxConfig:
		req, err := http.NewRequest(http.MethodGet, a.base+"/api/tax-config", nil)
		return req, k, err
	case kindSlotChange:
		// A new buy placed in the next slot.
		uuid := fmt.Sprintf("load-offer-%d", n)
		item := a.quotePool[int(n)%len(a.quotePool)]
		now := time.Now().UnixMilli()
		a.mu.Lock()
		a.offer = uuid
		a.mu.Unlock()
		body := observationBatch(fmt.Sprintf("slot-%d", n), []map[string]any{{
			"uuid": uuid, "origin": "posted", "item_id": item, "item_name": "Item", "is_buy": true, "price": 10,
			"qty_filled": 0, "qty_total": 100, "slot": n % 8, "state": "BUYING", "posted_at_ms": now, "completed_at_ms": nil,
		}}, observation(fmt.Sprintf("slot-%d-posted", n), uuid, 0, now, 0, "BUYING", "posted"))
		req, err := a.pluginRequest(http.MethodPost, a.path("/offer-observations"), body)
		return req, k, err
	case kindEvidence:
		// The five-minute pass: a progress Observation for the newest buy,
		// or an empty batch when the Character has placed none yet.
		a.mu.Lock()
		offer := a.offer
		a.mu.Unlock()
		var obs []map[string]any
		if offer != "" {
			obs = append(obs, observation(fmt.Sprintf("evidence-%d", n), offer, n, time.Now().UnixMilli(), n%100, "BUYING", "fill_change"))
		}
		req, err := a.pluginRequest(http.MethodPost, a.path("/offer-observations"), observationBatch(fmt.Sprintf("evidence-%d", n), nil, obs...))
		return req, k, err
	}
	return nil, k, fmt.Errorf("unplanned kind %s", k)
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

var errNoSourceAddresses = errors.New("this host routes only 127.0.0.1")
