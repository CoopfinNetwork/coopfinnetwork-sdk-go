// Package coopfinnetwork is the official Go SDK for the CoopFinNetwork API:
// checkout payments, cards (Visa and Mastercard), eSIM, airtime and wallet, with a sandbox.
//
//	cfn, _ := coopfinnetwork.New(coopfinnetwork.Options{APIKey: key, SecretKey: secret}) // sandbox by default
//	s, err := cfn.Checkout.CreateSession(ctx, coopfinnetwork.Params{
//		"order_id": "order-1043", "amount": "25.00", "description": "Order #1043",
//		"success_url": "https://shop.example.com/paid", "error_url": "https://shop.example.com/failed",
//	})
//
// Parameters and fields keep the API's own names (snake_case), so the API documentation applies as is.
package coopfinnetwork

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// DefaultBaseURL is the production API.
const DefaultBaseURL = "https://api.coopfinnetwork.com"

// Params is a JSON object sent to (or returned by) the API.
type Params = map[string]any

// Error is returned for every failed call. Status is 0 for network errors and timeouts.
type Error struct {
	Status  int
	Message string
	Body    Params
	// Auth is true when the API or secret key was refused.
	Auth bool
}

func (e *Error) Error() string { return e.Message }

// Options configure a Client. Environment defaults to "sandbox" (no real money); use "live" for real payments.
type Options struct {
	APIKey      string
	SecretKey   string
	Environment string
	BaseURL     string
	Timeout     time.Duration
	HTTPClient  *http.Client
}

// Client talks to the API. It is safe for concurrent use.
type Client struct {
	env, base, key, secret string
	http                   *http.Client

	mu    sync.Mutex
	token string
	exp   time.Time

	Checkout     *Checkout
	CardPayments *CardPayments
	Cardholders  *Cardholders
	Cards        *Cards
	Esim         *Esim
	Airtime      *Airtime
	Wallet       *Wallet
}

// New creates a client.
func New(o Options) (*Client, error) {
	if o.APIKey == "" || o.SecretKey == "" {
		return nil, errors.New("APIKey and SecretKey are required")
	}
	env := o.Environment
	if env == "" {
		env = "sandbox"
	}
	if env != "sandbox" && env != "live" {
		return nil, errors.New("Environment must be \"sandbox\" or \"live\"")
	}
	base := o.BaseURL
	if base == "" {
		base = DefaultBaseURL
	}
	hc := o.HTTPClient
	if hc == nil {
		t := o.Timeout
		if t == 0 {
			t = 30 * time.Second
		}
		hc = &http.Client{Timeout: t}
	}
	c := &Client{env: env, base: strings.TrimRight(base, "/"), key: o.APIKey, secret: o.SecretKey, http: hc}
	c.Checkout, c.Cardholders, c.Cards = &Checkout{c}, &Cardholders{c}, &Cards{c}
	c.Esim, c.Airtime, c.Wallet = &Esim{c}, &Airtime{c}, &Wallet{c}
	c.CardPayments = &CardPayments{c}
	return c, nil
}

// Environment returns "sandbox" or "live".
func (c *Client) Environment() string { return c.env }

func decode(raw []byte) Params {
	i := bytes.IndexByte(raw, '{') // the API may print PHP warnings before the JSON
	if i < 0 {
		return nil
	}
	var m Params
	if json.Unmarshal(raw[i:], &m) != nil {
		return nil
	}
	return m
}

func message(body Params, status int) string {
	if body != nil {
		if m, ok := body["message"].(string); ok && m != "" {
			return m
		}
		if ms, ok := body["messages"].([]any); ok && len(ms) > 0 {
			parts := make([]string, 0, len(ms))
			for _, m := range ms {
				parts = append(parts, fmt.Sprint(m))
			}
			return strings.Join(parts, " ")
		}
	}
	return fmt.Sprintf("Request failed (HTTP %d).", status)
}

func (c *Client) send(ctx context.Context, method, u string, headers map[string]string, body []byte) (int, []byte, string, error) {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return 0, nil, "", &Error{Message: "Network error: " + err.Error()}
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, err := c.http.Do(req)
	if err != nil {
		msg := "Network error: " + err.Error()
		if errors.Is(err, context.DeadlineExceeded) {
			msg = "The request timed out."
		}
		return 0, nil, "", &Error{Message: msg}
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		return 0, nil, "", &Error{Message: "Network error: " + err.Error()}
	}
	return res.StatusCode, raw, res.Header.Get("Content-Type"), nil
}

func (c *Client) authenticate(ctx context.Context, force bool) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !force && c.token != "" && time.Now().Before(c.exp) {
		return c.token, nil
	}
	payload, _ := json.Marshal(Params{"api_key": c.key, "secret_key": c.secret})
	status, raw, _, err := c.send(ctx, "POST", c.base+"/v1/"+c.env+"/token", map[string]string{"Content-Type": "application/json", "Accept": "application/json"}, payload)
	if err != nil {
		return "", err
	}
	d := decode(raw)
	tok, _ := d["token"].(string)
	if tok == "" {
		msg, _ := d["message"].(string)
		if msg == "" {
			msg = "Authentication failed: check your API key and secret key, and that they belong to the " + c.env + " environment."
		}
		return "", &Error{Status: status, Message: msg, Body: d, Auth: true}
	}
	ttl := 86400.0
	if e, ok := d["expires_in"].(float64); ok && e > 0 {
		ttl = e
	}
	if ttl < 360 {
		ttl = 360
	}
	c.token, c.exp = tok, time.Now().Add(time.Duration(ttl-300)*time.Second)
	return c.token, nil
}

// Request calls any endpoint. path is relative to /v1/{environment}, e.g. "/wallet/get_balance".
// It returns the decoded JSON object.
func (c *Client) Request(ctx context.Context, method, path string, query url.Values, body any) (Params, error) {
	_, d, err := c.request(ctx, method, path, query, body, false)
	return d, err
}

// RequestBytes is like Request for endpoints that answer with an image (the eSIM QR code).
func (c *Client) RequestBytes(ctx context.Context, method, path string, query url.Values) ([]byte, error) {
	raw, _, err := c.request(ctx, method, path, query, nil, true)
	return raw, err
}

func (c *Client) request(ctx context.Context, method, path string, query url.Values, body any, binary bool) ([]byte, Params, error) {
	u := c.base + "/v1/" + c.env + path
	if len(query) > 0 {
		q := url.Values{}
		for k, vs := range query {
			for _, v := range vs {
				if v != "" {
					q.Add(k, v)
				}
			}
		}
		if enc := q.Encode(); enc != "" {
			u += "?" + enc
		}
	}
	var payload []byte
	if body != nil {
		payload, _ = json.Marshal(body)
	}
	var status int
	var raw []byte
	var ctype string
	for attempt := 0; attempt < 2; attempt++ {
		tok, err := c.authenticate(ctx, attempt == 1)
		if err != nil {
			return nil, nil, err
		}
		var serr error
		status, raw, ctype, serr = c.send(ctx, strings.ToUpper(method), u, map[string]string{"Authorization": "Bearer " + tok, "Content-Type": "application/json", "Accept": "application/json"}, payload)
		if serr != nil {
			return nil, nil, serr
		}
		if status != 401 { // an expired token: renew it once and retry
			break
		}
	}
	if binary && status >= 200 && status < 300 && strings.HasPrefix(strings.ToLower(ctype), "image/") {
		return raw, nil, nil
	}
	d := decode(raw)
	if status < 200 || status >= 300 || d == nil || d["status"] == "error" {
		return nil, nil, &Error{Status: status, Message: message(d, status), Body: d, Auth: status == 401}
	}
	return nil, d, nil
}

func q(kv ...string) url.Values {
	v := url.Values{}
	for i := 0; i+1 < len(kv); i += 2 {
		v.Set(kv[i], kv[i+1])
	}
	return v
}

// Checkout: hosted payment page (MonCash, USDT, USDC).
type Checkout struct{ c *Client }

// CreateSession creates a hosted checkout session: send your customer to checkout_url.
// The same order_id with the same amount returns the same session.
func (s *Checkout) CreateSession(ctx context.Context, p Params) (Params, error) {
	return s.c.Request(ctx, "POST", "/payment/checkout/create_session", nil, p)
}

// GetSession reads a session and its payments by your order_id. "paid" is true once a payment succeeded.
func (s *Checkout) GetSession(ctx context.Context, orderID string) (Params, error) {
	return s.c.Request(ctx, "GET", "/payment/checkout/get_session", q("order_id", orderID), nil)
}

// CancelSubscription cancels the subscription of an order (live only). With atPeriodEnd it runs until the end of the paid period;
// without it, it stops now (no refund).
func (s *Checkout) CancelSubscription(ctx context.Context, orderID string, atPeriodEnd bool) (Params, error) {
	return s.c.Request(ctx, "POST", "/payment/checkout/cancel_subscription", nil, Params{"order_id": orderID, "at_period_end": atPeriodEnd})
}

// CardPayments are Visa and Mastercard payments from your customers (not the cards you issue: see Cards).
// Live needs the Card payments service.
type CardPayments struct{ c *Client }

// Create starts a card payment: send your customer to payment_url. Amount in USD, your own unique reference_id.
// Add interval "month" or "year" (with email, live only) for a subscription.
func (s *CardPayments) Create(ctx context.Context, p Params) (Params, error) {
	return s.c.Request(ctx, "POST", "/payment/card/create_payment", nil, p)
}

// Get reads a card payment by your reference_id. "paid" is true once it succeeded.
func (s *CardPayments) Get(ctx context.Context, referenceID string) (Params, error) {
	return s.c.Request(ctx, "GET", "/payment/card/get_payment", q("reference_id", referenceID), nil)
}

// Cardholders are the KYC-verified people cards are issued to.
type Cardholders struct{ c *Client }

// Create registers a cardholder (KYC data and image URLs). Required before issuing a card.
func (s *Cardholders) Create(ctx context.Context, p Params) (Params, error) {
	return s.c.Request(ctx, "POST", "/cardholder/create_cardholder", nil, p)
}

// Get reads a cardholder.
func (s *Cardholders) Get(ctx context.Context, cardholderID string) (Params, error) {
	return s.c.Request(ctx, "GET", "/cardholder/get_cardholder", q("cardholder_id", cardholderID), nil)
}

// Cards are virtual cards. The first argument is the brand: "visa" or "mastercard".
type Cards struct{ c *Client }

func brand(b string) (string, error) {
	v := strings.ToLower(b)
	if v != "visa" && v != "mastercard" {
		return "", errors.New("brand must be \"visa\" or \"mastercard\"")
	}
	return v, nil
}

// Create issues a virtual card: cardholder_id, reference (optional). Visa returns the card details once, here only.
func (s *Cards) Create(ctx context.Context, b string, p Params) (Params, error) {
	v, err := brand(b)
	if err != nil {
		return nil, err
	}
	return s.c.Request(ctx, "POST", "/"+v+"/create_virtualcard", nil, p)
}

// Get returns card details and balance. full adds the number and CVV (read at the issuer, never stored by us).
func (s *Cards) Get(ctx context.Context, b, cardID string, full bool) (Params, error) {
	v, err := brand(b)
	if err != nil {
		return nil, err
	}
	f := ""
	if full {
		f = "1"
	}
	return s.c.Request(ctx, "GET", "/"+v+"/get_virtualcard", q("card_id", cardID, "full", f), nil)
}

// Fund funds a card from your wallet: card_id, amount, reference (optional).
// A Visa top-up may answer "pending" (webhooks card.fund.completed / card.fund.failed).
func (s *Cards) Fund(ctx context.Context, b string, p Params) (Params, error) {
	v, err := brand(b)
	if err != nil {
		return nil, err
	}
	path := "/mastercard/fund_virtualcard"
	if v == "visa" {
		path = "/visa/fund_card"
	}
	return s.c.Request(ctx, "POST", path, nil, p)
}

// FundStatus reads the status of a Visa top-up, by request_id or reference (pass "" for the other).
func (s *Cards) FundStatus(ctx context.Context, requestID, reference string) (Params, error) {
	return s.c.Request(ctx, "GET", "/visa/get_fund", q("request_id", requestID, "reference", reference), nil)
}

// Transactions lists a card's transactions. page may be "" for the first page.
func (s *Cards) Transactions(ctx context.Context, b, cardID, page string) (Params, error) {
	v, err := brand(b)
	if err != nil {
		return nil, err
	}
	return s.c.Request(ctx, "GET", "/"+v+"/get_virtualcard_transactions", q("card_id", cardID, "page", page), nil)
}

// Limits returns Mastercard company limits (and the card's usage when cardID is not empty).
func (s *Cards) Limits(ctx context.Context, cardID string) (Params, error) {
	return s.c.Request(ctx, "GET", "/mastercard/get_limits", q("card_id", cardID), nil)
}

// Esim sells travel data plans as an eSIM.
type Esim struct{ c *Client }

// Plans lists covered countries (country == "") or the plans that cover a country, with prices.
func (s *Esim) Plans(ctx context.Context, country string) (Params, error) {
	return s.c.Request(ctx, "GET", "/esim/plans", q("country", country), nil)
}

// Order orders an eSIM. Pass a unique "reference" (idempotency): replaying it never orders twice.
// Optional "customer_email" receives the install code by email.
func (s *Esim) Order(ctx context.Context, p Params) (Params, error) {
	return s.c.Request(ctx, "POST", "/esim/order", nil, p)
}

// Status reads one order (by ref) with its install code and remaining data, or your latest orders when ref is "".
func (s *Esim) Status(ctx context.Context, ref string) (Params, error) {
	return s.c.Request(ctx, "GET", "/esim/status", q("ref", ref), nil)
}

// QR returns the install QR code of a ready eSIM, as PNG bytes.
func (s *Esim) QR(ctx context.Context, ref string) ([]byte, error) {
	return s.c.RequestBytes(ctx, "GET", "/esim/qr", q("ref", ref))
}

// Airtime tops up mobile phones abroad.
type Airtime struct{ c *Client }

// Operators lists the operators of a country, or detects the operator of a phone number.
func (s *Airtime) Operators(ctx context.Context, country, phone string) (Params, error) {
	return s.c.Request(ctx, "GET", "/airtime/operators", q("country", country, "phone", phone), nil)
}

// Send sends a top-up. Pass a unique "reference" (idempotency).
func (s *Airtime) Send(ctx context.Context, p Params) (Params, error) {
	return s.c.Request(ctx, "POST", "/airtime/send", nil, p)
}

// Status reads one top-up (by ref), or your latest ones when ref is "".
func (s *Airtime) Status(ctx context.Context, ref string) (Params, error) {
	return s.c.Request(ctx, "GET", "/airtime/status", q("ref", ref), nil)
}

// Wallet is your USD balance.
type Wallet struct{ c *Client }

// Balance returns the wallet balance.
func (s *Wallet) Balance(ctx context.Context) (Params, error) {
	return s.c.Request(ctx, "GET", "/wallet/get_balance", nil, nil)
}
