package coopfinnetwork

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func server(t *testing.T, h func(w http.ResponseWriter, r *http.Request)) (*Client, *httptest.Server) {
	s := httptest.NewServer(http.HandlerFunc(h))
	c, err := New(Options{APIKey: "k", SecretKey: "s", BaseURL: s.URL})
	if err != nil {
		t.Fatal(err)
	}
	return c, s
}

func TestTokenReusedAndRoutes(t *testing.T) {
	var tokens int32
	var paths []string
	c, s := server(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/sandbox/token" {
			atomic.AddInt32(&tokens, 1)
			json.NewEncoder(w).Encode(Params{"token": "T1"})
			return
		}
		if r.Header.Get("Authorization") != "Bearer T1" {
			t.Errorf("missing bearer header")
		}
		paths = append(paths, r.Method+" "+r.URL.RequestURI())
		w.Write([]byte(`<br />Warning: x` + "\n" + `{"status":"success"}`))
	})
	defer s.Close()
	ctx := context.Background()
	c.Cardholders.Get(ctx, "ch_1")
	c.Cards.Create(ctx, "Visa", Params{"cardholder_id": "ch_1"})
	c.Cards.Get(ctx, "mastercard", "vc_1", true)
	c.Cards.Fund(ctx, "visa", Params{"card_id": "vc_1", "amount": 25})
	c.Cards.Fund(ctx, "mastercard", Params{"card_id": "vc_2", "amount": 10})
	c.Cards.FundStatus(ctx, "", "r9")
	c.Checkout.GetSession(ctx, "o 1")
	if tokens != 1 {
		t.Errorf("token requested %d times", tokens)
	}
	want := []string{
		"GET /v1/sandbox/cardholder/get_cardholder?cardholder_id=ch_1",
		"POST /v1/sandbox/visa/create_virtualcard",
		"GET /v1/sandbox/mastercard/get_virtualcard?card_id=vc_1&full=1",
		"POST /v1/sandbox/visa/fund_card",
		"POST /v1/sandbox/mastercard/fund_virtualcard",
		"GET /v1/sandbox/visa/get_fund?reference=r9",
		"GET /v1/sandbox/payment/checkout/get_session?order_id=o+1",
	}
	for i, w := range want {
		if i >= len(paths) || paths[i] != w {
			t.Errorf("call %d: got %q want %q", i, paths, w)
			break
		}
	}
	if _, err := c.Cards.Create(ctx, "amex", nil); err == nil {
		t.Errorf("unknown brand accepted")
	}
}

func TestErrorsAndRenewal(t *testing.T) {
	var n int32
	c, s := server(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/sandbox/token" {
			json.NewEncoder(w).Encode(Params{"token": "T" + string(rune('0'+atomic.AddInt32(&n, 1)))})
			return
		}
		if r.Header.Get("Authorization") == "Bearer T1" {
			w.WriteHeader(401)
			w.Write([]byte(`{"status":"error","message":"The token has expired"}`))
			return
		}
		if r.URL.Path == "/v1/sandbox/esim/qr" {
			w.Header().Set("Content-Type", "image/png")
			w.Write([]byte("\x89PNG"))
			return
		}
		w.WriteHeader(400)
		w.Write([]byte(`{"status":"error","messages":["Invalid email address.","amount is required"]}`))
	})
	defer s.Close()
	ctx := context.Background()
	_, err := c.Checkout.CreateSession(ctx, Params{})
	e, ok := err.(*Error)
	if !ok || e.Status != 400 || e.Message != "Invalid email address. amount is required" || n != 2 {
		t.Fatalf("unexpected: %v (tokens %d)", err, n)
	}
	png, err := c.Esim.QR(ctx, "ESM1")
	if err != nil || string(png) != "\x89PNG" {
		t.Errorf("qr: %v %q", err, png)
	}
}

func TestBadKeys(t *testing.T) {
	c, s := server(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"status":"error","message":"Invalid secret_key or public_key."}`))
	})
	defer s.Close()
	_, err := c.Wallet.Balance(context.Background())
	if e, ok := err.(*Error); !ok || !e.Auth {
		t.Errorf("expected an auth error, got %v", err)
	}
	if _, err := New(Options{APIKey: "k"}); err == nil {
		t.Errorf("missing secret accepted")
	}
}
