# CoopFinNetwork SDK for Go

Go 1.18+, standard library only.

```
go get github.com/CoopfinNetwork/coopfinnetwork-sdk-go
```

```go
cfn, _ := coopfinnetwork.New(coopfinnetwork.Options{
    APIKey: os.Getenv("CFN_API_KEY"), SecretKey: os.Getenv("CFN_SECRET_KEY"),
    Environment: "sandbox", // default; "live" for real payments
})
s, err := cfn.Checkout.CreateSession(ctx, coopfinnetwork.Params{
    "order_id": "order-1043", "amount": "25.00", "description": "Order #1043",
    "success_url": "https://shop.example.com/paid", "error_url": "https://shop.example.com/failed",
})
fmt.Println(s["checkout_url"])
st, _ := cfn.Checkout.GetSession(ctx, "order-1043") // st["paid"] == true once paid
```

Services: `Checkout`, `Cardholders`, `Cards` (brand `"visa"` or `"mastercard"` first), `Esim` (`Plans`, `Order`, `Status`, `QR`),
`Airtime` (`Operators`, `Send`, `Status`), `Wallet`, plus `Request` for any endpoint. Parameters keep the API's own names.
Orders and top-ups take a `reference`: replaying it never charges twice. Every failure is a `*coopfinnetwork.Error`
(`Status`, `Message`, `Body`, `Auth`). Docs: https://docs.coopfinnetwork.com · Sandbox is the default environment.

Tests: `go test ./...`

## Card payments

Visa and Mastercard from your customers: they go straight to the card page. Live needs the Card payments service
and a payout account; in the sandbox you simulate success or failure. Minimum 5 USD.

```go
p, err := cfn.CardPayments.Create(ctx, coopfinnetwork.Params{"reference_id": "order-1044", "amount": "25.00", "description": "Order #1044",
	"success_url": "https://shop.example.com/paid", "error_url": "https://shop.example.com/failed"})
// send the customer to p["payment_url"], then:
s, err := cfn.CardPayments.Get(ctx, "order-1044") // s["paid"]
_, err = cfn.Checkout.CancelSubscription(ctx, "plan-7", true)
```

