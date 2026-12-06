package services

import (
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/verssache/bepsweep/internal/database/repositories"
	"github.com/verssache/bepsweep/internal/models"
	"github.com/verssache/bepsweep/internal/money"
)

func TestSignWebhookMatchesReferenceVerifier(t *testing.T) {
	body := []byte(`{"event":"invoice.paid","invoice":{"id":1}}`)
	ts := "1700000000"
	sig := signWebhook("s3cret", ts, body)

	if !VerifyWebhookSignature("s3cret", ts, sig, body) {
		t.Fatal("signature did not verify")
	}
	if VerifyWebhookSignature("wrong", ts, sig, body) {
		t.Fatal("wrong secret verified")
	}
	if VerifyWebhookSignature("s3cret", ts, sig, append(body, ' ')) {
		t.Fatal("tampered body verified")
	}
	if VerifyWebhookSignature("s3cret", "1700000001", sig, body) {
		t.Fatal("tampered timestamp verified")
	}
}

func TestInvoicePayloadIsExactAndComplete(t *testing.T) {
	inv := &models.Invoice{
		ID:             42,
		ExternalID:     "order-1",
		Status:         models.InvoiceStatusPending,
		AmountWei:      mustParse("12.345678901234567890"),
		ReceivedWei:    mustParse("2.5"),
		PaymentAddress: "0xabc",
		ChainID:        56,
		ExpiresAt:      time.Unix(1700000000, 0).UTC(),
		CreatedAt:      time.Unix(1699990000, 0).UTC(),
	}
	p := NewInvoicePayload(inv)
	if p.AmountWei != "12345678901234567890" {
		t.Fatalf("amount_wei = %s", p.AmountWei)
	}
	if p.RemainingWei != "9845678901234567890" {
		t.Fatalf("remaining_wei = %s", p.RemainingWei)
	}
	// FormatFull trims insignificant trailing zeros but keeps >= 2 decimals.
	if p.Amount != "12.34567890123456789" {
		t.Fatalf("amount = %s", p.Amount)
	}
}

// TestDispatcherRetriesWithBackoff drives the dispatcher logic directly against
// a fake HTTP transport; it needs no database.
func TestWebhookPayloadRoundTripsAsJSON(t *testing.T) {
	body, err := json.Marshal(map[string]any{
		"event":   models.WebhookEventInvoiceCreated,
		"invoice": NewInvoicePayload(&models.Invoice{ID: 1, AmountWei: mustParse("1")}),
	})
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded["event"] != models.WebhookEventInvoiceCreated {
		t.Fatalf("event = %v", decoded["event"])
	}
}

func TestDispatchPostSetsSignedHeaders(t *testing.T) {
	var gotReq *http.Request
	transport2 := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		gotReq = r
		rec := httptest.NewRecorder()
		rec.WriteHeader(http.StatusOK)
		return rec.Result(), nil
	})

	d := &WebhookDispatcher{client: &http.Client{Transport: transport2}}
	endpoint := &models.WebhookEndpoint{ID: 9, URL: "https://merchant.example/hook", Secret: "whsec"}
	delivery := &models.WebhookDelivery{ID: 3, EventType: models.WebhookEventInvoicePaid, Payload: []byte(`{"a":1}`)}

	status, errMsg := d.post(t.Context(), endpoint, delivery)
	if status != http.StatusOK || errMsg != "" {
		t.Fatalf("post = %d %q", status, errMsg)
	}
	if gotReq.Header.Get("X-BepSweep-Signature") == "" {
		t.Fatal("missing signature header")
	}
	if gotReq.Header.Get("X-BepSweep-Event") != models.WebhookEventInvoicePaid {
		t.Fatalf("event header = %s", gotReq.Header.Get("X-BepSweep-Event"))
	}
	ts := gotReq.Header.Get("X-BepSweep-Timestamp")
	if !VerifyWebhookSignature("whsec", ts, gotReq.Header.Get("X-BepSweep-Signature"), []byte(`{"a":1}`)) {
		t.Fatal("delivered signature invalid")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func mustParse(s string) *big.Int {
	return money.MustParse(s)
}

var _ = repositories.NewWebhookRepository
