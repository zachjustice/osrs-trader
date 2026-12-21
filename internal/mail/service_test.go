package mail

// service_test.go covers Service, the composed value a lifecycle feature
// holds: what "configured" means, and that one Config really does build
// every piece consistently.

import (
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
)

func TestServiceZeroValueIsUnconfigured(t *testing.T) {
	if (Service{}).Configured() {
		t.Error("the zero Service reports itself configured")
	}
	partial := Service{Transport: &Sink{}}
	if partial.Configured() {
		t.Error("a Service with no link builder or limiters reports itself configured")
	}
}

func TestNewServiceBuildsEveryPieceFromOneConfig(t *testing.T) {
	svc, err := NewService(Config{
		SMTPHost: "smtp.example.com", SMTPPort: 587,
		SMTPUsername: "u", SMTPPassword: "p",
		Sender:             auth.NormalizedEmail{Display: "flip@example.com", Key: "flip@example.com"},
		Origin:             "https://flip.example.com",
		EmailHashKey:       make([]byte, 32),
		MaxConcurrentSends: 2,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	if !svc.Configured() {
		t.Fatal("NewService returned an unconfigured Service")
	}
	link, err := svc.Links.Link(auth.ActionChangeEmail, mustToken(t))
	if err != nil {
		t.Fatalf("Link: %v", err)
	}
	if !strings.HasPrefix(link, "https://flip.example.com"+pathChangeEmail+"#") {
		t.Errorf("link = %q, want the configured origin and the change-email page", link)
	}
}

func TestNewServiceRefusesAnInvalidOrigin(t *testing.T) {
	if _, err := NewService(Config{Origin: "http://flip.example.com", EmailHashKey: make([]byte, 32)}); err == nil {
		t.Fatal("NewService accepted a non-HTTPS origin")
	}
}
