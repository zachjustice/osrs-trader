package stripefake

import (
	"encoding/json"
	"net/http"
	"time"
)

// controlRoutes expose the Fake's test operations over HTTP for the e2e
// suite and tools/qa, which run the fake as a separate process.
func (f *Fake) controlRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /_fake/clock", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Unix int64 `json:"unix"`
		}
		if !decodeControl(w, r, &body) {
			return
		}
		if body.Unix <= 0 {
			writeControl(w, http.StatusBadRequest, map[string]string{"error": "invalid unix time"})
			return
		}
		f.SetNow(time.Unix(body.Unix, 0))
		controlResult(w, nil)
	})
	mux.HandleFunc("POST /_fake/checkout/{id}/pay", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Outcome Outcome `json:"outcome"`
		}
		if !decodeControl(w, r, &body) {
			return
		}
		if body.Outcome == "" {
			body.Outcome = Paid
		}
		controlResult(w, f.Pay(r.PathValue("id"), body.Outcome))
	})
	mux.HandleFunc("POST /_fake/checkout/{id}/expire", func(w http.ResponseWriter, r *http.Request) {
		controlResult(w, f.Expire(r.PathValue("id")))
	})
	mux.HandleFunc("POST /_fake/subscriptions/{id}/settle", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Paid bool `json:"paid"`
		}
		if !decodeControl(w, r, &body) {
			return
		}
		controlResult(w, f.Settle(r.PathValue("id"), body.Paid))
	})
	mux.HandleFunc("POST /_fake/subscriptions/{id}/settle-upgrade", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Paid bool `json:"paid"`
		}
		if !decodeControl(w, r, &body) {
			return
		}
		controlResult(w, f.SettleUpgrade(r.PathValue("id"), body.Paid))
	})
	mux.HandleFunc("POST /_fake/subscriptions/{id}/near-period-end", func(w http.ResponseWriter, r *http.Request) { controlResult(w, f.NearPeriodEnd(r.PathValue("id"))) })
	mux.HandleFunc("POST /_fake/subscriptions/{id}/open-invoice", func(w http.ResponseWriter, r *http.Request) { controlResult(w, f.OpenInvoice(r.PathValue("id"))) })
	mux.HandleFunc("POST /_fake/subscriptions/{id}/fail-renewal", func(w http.ResponseWriter, r *http.Request) { controlResult(w, f.FailRenewal(r.PathValue("id"))) })
	mux.HandleFunc("POST /_fake/subscriptions/{id}/retry-invoice", func(w http.ResponseWriter, r *http.Request) { controlResult(w, f.RetryInvoice(r.PathValue("id"))) })
	mux.HandleFunc("POST /_fake/subscriptions/{id}/pay-invoice", func(w http.ResponseWriter, r *http.Request) { controlResult(w, f.PayInvoice(r.PathValue("id"))) })
	mux.HandleFunc("POST /_fake/subscriptions/{id}/cancel", func(w http.ResponseWriter, r *http.Request) {
		controlResult(w, f.Cancel(r.PathValue("id")))
	})
	mux.HandleFunc("POST /_fake/customers/{id}/refund", func(w http.ResponseWriter, r *http.Request) {
		f.Refund(r.PathValue("id"))
		controlResult(w, nil)
	})
	mux.HandleFunc("POST /_fake/hold", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Hold bool `json:"hold"`
		}
		if !decodeControl(w, r, &body) {
			return
		}
		f.Hold(body.Hold)
		controlResult(w, nil)
	})
	mux.HandleFunc("POST /_fake/release", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Reverse   bool `json:"reverse"`
			Duplicate bool `json:"duplicate"`
		}
		if !decodeControl(w, r, &body) {
			return
		}
		writeControl(w, http.StatusOK, f.Release(body.Reverse, body.Duplicate))
	})
	mux.HandleFunc("POST /_fake/drop", func(w http.ResponseWriter, r *http.Request) {
		f.Drop()
		controlResult(w, nil)
	})
	mux.HandleFunc("POST /_fake/fail", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Operation string `json:"operation"`
			Count     int    `json:"count"`
		}
		if !decodeControl(w, r, &body) {
			return
		}
		f.FailNext(body.Operation, body.Count)
		controlResult(w, nil)
	})
	mux.HandleFunc("GET /_fake/state", func(w http.ResponseWriter, r *http.Request) {
		writeControl(w, http.StatusOK, f.Snapshot())
	})
	mux.HandleFunc("GET /_fake/requests", func(w http.ResponseWriter, r *http.Request) {
		writeControl(w, http.StatusOK, f.Requests())
	})
	mux.HandleFunc("GET /_fake/events", func(w http.ResponseWriter, r *http.Request) {
		writeControl(w, http.StatusOK, f.Events())
	})
	mux.HandleFunc("GET /_fake/deliveries", func(w http.ResponseWriter, r *http.Request) {
		writeControl(w, http.StatusOK, f.Deliveries())
	})
}

func decodeControl(w http.ResponseWriter, r *http.Request, dst any) bool {
	if r.ContentLength == 0 {
		return true
	}
	if err := json.NewDecoder(r.Body).Decode(dst); err != nil {
		writeControl(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return false
	}
	return true
}

func controlResult(w http.ResponseWriter, err error) {
	if err != nil {
		writeControl(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	writeControl(w, http.StatusOK, map[string]bool{"ok": true})
}

func writeControl(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
