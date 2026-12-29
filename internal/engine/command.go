package engine

import (
	"encoding/binary"
	"errors"
	"fmt"

	"stockexchange/internal/book"
)

// Symbol is one made-up company on the exchange.
type Symbol struct {
	Name    string
	Company string
	// Reference is a starting price in paise, used by the robots and by the
	// screen before the first trade. Matching never looks at it.
	Reference int64
}

// Symbols is fixed. Its order is part of the log format, because commands
// store a symbol by its position here. Only ever add to the end.
var Symbols = []Symbol{
	{"NOVA", "Nova Robotics", 125000},
	{"ORBIT", "Orbit Aerospace", 48000},
	{"PIXEL", "Pixel Studios", 9600},
}

// SymbolIndex finds a symbol by name.
func SymbolIndex(name string) (int, bool) {
	for i, s := range Symbols {
		if s.Name == name {
			return i, true
		}
	}
	return 0, false
}

// Limits on one order. MaxPrice times MaxQty is far below the int64 limit.
const (
	MaxPrice       = 1_000_000_000 // paise, which is ₹1 crore
	MaxQty         = 1_000_000
	MaxClientID    = 64
	MaxOpenOrders  = 1000 // waiting orders per account
	RememberOrders = 2000 // finished orders per account kept for repeat protection
)

// Kind says what a command does.
type Kind uint8

const (
	OpenAccount Kind = 1
	PlaceOrder  Kind = 2
	CancelOrder Kind = 3
)

// Command is a request to change the exchange. Commands are what the log
// stores, so everything needed to repeat the change must be in here.
type Command struct {
	Kind    Kind
	Account uint64

	// OpenAccount
	Cash   int64
	Shares []int64

	// PlaceOrder
	ClientID string
	Symbol   int
	Side     book.Side
	Type     book.Type
	Price    int64
	Qty      int64

	// CancelOrder
	OrderID uint64
}

// ErrInvalid wraps every problem found by Validate.
var ErrInvalid = errors.New("invalid request")

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

// Validate checks everything that does not depend on the current state.
func (c Command) Validate() error {
	if c.Account == 0 {
		return invalid("account is missing")
	}
	switch c.Kind {
	case OpenAccount:
		if c.Cash < 0 {
			return invalid("cash must not be negative")
		}
		if len(c.Shares) != len(Symbols) {
			return invalid("need shares for %d symbols", len(Symbols))
		}
		for _, s := range c.Shares {
			if s < 0 {
				return invalid("shares must not be negative")
			}
		}
	case PlaceOrder:
		if len(c.ClientID) == 0 || len(c.ClientID) > MaxClientID {
			return invalid("client order ID must be 1 to %d characters", MaxClientID)
		}
		for i := 0; i < len(c.ClientID); i++ {
			if c.ClientID[i] <= ' ' || c.ClientID[i] > '~' {
				return invalid("client order ID must be plain letters, digits or symbols")
			}
		}
		if c.Symbol < 0 || c.Symbol >= len(Symbols) {
			return invalid("unknown symbol")
		}
		if c.Side != book.Buy && c.Side != book.Sell {
			return invalid("side must be buy or sell")
		}
		if c.Qty < 1 || c.Qty > MaxQty {
			return invalid("quantity must be from 1 to %d", MaxQty)
		}
		switch c.Type {
		case book.Limit:
			if c.Price < 1 || c.Price > MaxPrice {
				return invalid("price must be from 1 to %d paise", MaxPrice)
			}
		case book.Market:
			if c.Price != 0 {
				return invalid("a market order has no price")
			}
		default:
			return invalid("type must be limit or market")
		}
	case CancelOrder:
		if c.OrderID == 0 {
			return invalid("order ID is missing")
		}
	default:
		return invalid("unknown command")
	}
	return nil
}

// encode writes a command and its timestamp in a compact binary form.
func (c Command) encode(ts int64) []byte {
	b := make([]byte, 0, 48+len(c.ClientID))
	b = append(b, byte(c.Kind))
	b = binary.AppendVarint(b, ts)
	b = binary.AppendUvarint(b, c.Account)
	switch c.Kind {
	case OpenAccount:
		b = binary.AppendVarint(b, c.Cash)
		b = binary.AppendUvarint(b, uint64(len(c.Shares)))
		for _, s := range c.Shares {
			b = binary.AppendVarint(b, s)
		}
	case PlaceOrder:
		b = binary.AppendUvarint(b, uint64(len(c.ClientID)))
		b = append(b, c.ClientID...)
		b = append(b, byte(c.Symbol), byte(c.Side), byte(c.Type))
		b = binary.AppendVarint(b, c.Price)
		b = binary.AppendVarint(b, c.Qty)
	case CancelOrder:
		b = binary.AppendUvarint(b, c.OrderID)
	}
	return b
}

// reader decodes a record and remembers whether anything went wrong.
type reader struct {
	b   []byte
	bad bool
}

func (r *reader) byte() byte {
	if len(r.b) == 0 {
		r.bad = true
		return 0
	}
	v := r.b[0]
	r.b = r.b[1:]
	return v
}

func (r *reader) varint() int64 {
	v, n := binary.Varint(r.b)
	if n <= 0 {
		r.bad, r.b = true, nil
		return 0
	}
	r.b = r.b[n:]
	return v
}

func (r *reader) uvarint() uint64 {
	v, n := binary.Uvarint(r.b)
	if n <= 0 {
		r.bad, r.b = true, nil
		return 0
	}
	r.b = r.b[n:]
	return v
}

func decode(b []byte) (c Command, ts int64, err error) {
	r := &reader{b: b}
	c.Kind = Kind(r.byte())
	ts = r.varint()
	c.Account = r.uvarint()
	switch c.Kind {
	case OpenAccount:
		c.Cash = r.varint()
		n := r.uvarint()
		if n > uint64(len(r.b)) {
			r.bad, n = true, 0
		}
		for ; n > 0; n-- {
			c.Shares = append(c.Shares, r.varint())
		}
	case PlaceOrder:
		n := r.uvarint()
		if n > uint64(len(r.b)) {
			r.bad, n = true, 0
		}
		c.ClientID = string(r.b[:n])
		r.b = r.b[n:]
		c.Symbol = int(r.byte())
		c.Side = book.Side(r.byte())
		c.Type = book.Type(r.byte())
		c.Price = r.varint()
		c.Qty = r.varint()
	case CancelOrder:
		c.OrderID = r.uvarint()
	default:
		r.bad = true
	}
	if r.bad || len(r.b) != 0 {
		return Command{}, 0, errors.New("log record cannot be decoded")
	}
	return c, ts, nil
}
