package billing

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/internal/billing/stripefake"
)

func TestCancelCustomerExpiresRemainingCheckoutAfterAnotherCompletes(t *testing.T) {
	fake := stripefake.New(stripefake.Options{SecretKey: "sk_test_flip"})
	var firstID string
	completed := false
	handler := fake.Handler()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/checkout/sessions/"+firstID+"/expire" && !completed {
			completed = true
			if err := fake.Pay(firstID, stripefake.Paid); err != nil {
				t.Errorf("complete first Checkout: %v", err)
			}
		}
		handler.ServeHTTP(w, r)
	}))
	defer server.Close()
	fake.SetPublicURL(server.URL)
	client := NewClient(Config{SecretKey: "sk_test_flip", Prices: Prices{Monthly: "price_test_monthly"}}, server.URL)
	customerID, err := client.CreateCustomer(t.Context(), "deleted")
	if err != nil {
		t.Fatal(err)
	}
	plan, err := ParsePlan(1, "monthly")
	if err != nil {
		t.Fatal(err)
	}
	create := func(id string) string {
		t.Helper()
		checkout, err := client.CreateCheckout(t.Context(), CheckoutRequest{
			AccountRef: "deleted", PurchaseID: id, CustomerID: customerID, Plan: plan,
			SuccessURL: "https://example.com/success", CancelURL: "https://example.com/cancel",
			ExpiresAt: time.Now().Add(time.Hour),
		})
		if err != nil {
			t.Fatal(err)
		}
		return checkout.ID
	}
	firstID = create("first")
	secondID := create("second")
	if err := client.CancelCustomer(t.Context(), customerID, ""); err != nil {
		t.Fatal(err)
	}
	state := fake.Snapshot()
	if !completed || len(state.Sessions) != 2 || state.Sessions[0].Status != "complete" || state.Sessions[1].ID != secondID || state.Sessions[1].Status != "expired" {
		t.Fatalf("Checkout Sessions after cancellation: %+v", state.Sessions)
	}
	if len(state.Subscriptions) != 1 || state.Subscriptions[0].Status != "canceled" {
		t.Fatalf("Subscriptions after cancellation: %+v", state.Subscriptions)
	}
}
