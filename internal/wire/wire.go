// Package wire holds the JSON shapes shared by the HTTP API and the live feed.
// Money is always in paise.
package wire

import (
	"stockexchange/internal/book"
	"stockexchange/internal/engine"
	"stockexchange/internal/ledger"
)

// Order is what an order's owner sees.
type Order struct {
	ID        uint64 `json:"id"`
	ClientID  string `json:"clientOrderId"`
	Symbol    string `json:"symbol"`
	Side      string `json:"side"`
	Type      string `json:"type"`
	Price     int64  `json:"price"`
	Qty       int64  `json:"qty"`
	Filled    int64  `json:"filled"`
	Cancelled int64  `json:"cancelled"`
	Cost      int64  `json:"cost"`
	Status    string `json:"status"`
	Reason    string `json:"reason,omitempty"`
	CreatedAt int64  `json:"createdAt"`
	UpdatedAt int64  `json:"updatedAt"`
}

// FromOrder converts an engine order.
func FromOrder(o engine.Order) Order {
	reason := o.Reason.String()
	if o.Reject != engine.Accepted {
		reason = o.Reject.String()
	}
	return Order{
		ID: o.ID, ClientID: o.ClientID, Symbol: engine.Symbols[o.Symbol].Name, Side: o.Side.String(), Type: o.Type.String(),
		Price: o.Price, Qty: o.Qty, Filled: o.Filled, Cancelled: o.Cancelled, Cost: o.Cost,
		Status: o.Status.String(), Reason: reason, CreatedAt: o.CreatedAt, UpdatedAt: o.UpdatedAt,
	}
}

// Trade is public, so it never says who traded.
type Trade struct {
	ID    uint64 `json:"id"`
	Price int64  `json:"price"`
	Qty   int64  `json:"qty"`
	Side  string `json:"side"` // side of the order that arrived second
	Time  int64  `json:"time"`
}

// FromTrade converts an engine trade.
func FromTrade(t engine.Trade) Trade {
	return Trade{ID: t.ID, Price: t.Price, Qty: t.Qty, Side: t.TakerSide.String(), Time: t.Time}
}

// Account is an owner's balances.
type Account struct {
	Cash   ledger.Balance            `json:"cash"`
	Shares map[string]ledger.Balance `json:"shares"`
}

// FromAccount converts a ledger account.
func FromAccount(a ledger.Account) Account {
	out := Account{Cash: a.Cash, Shares: map[string]ledger.Balance{}}
	for i, b := range a.Shares {
		out.Shares[engine.Symbols[i].Name] = b
	}
	return out
}

// Level is a price and the quantity waiting there.
type Level [2]int64

// FromLevels converts book levels.
func FromLevels(levels []book.Level) []Level {
	out := make([]Level, len(levels))
	for i, l := range levels {
		out[i] = Level{l.Price, l.Qty}
	}
	return out
}
