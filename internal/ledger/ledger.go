// Package ledger tracks who owns what: cash and shares, free and locked.
//
// Money is always a whole number of paise. Every operation either fully works
// or changes nothing and returns an error.
package ledger

import (
	"errors"
	"fmt"
	"math"
	"sort"
)

var (
	ErrNoAccount     = errors.New("account does not exist")
	ErrAccountExists = errors.New("account already exists")
	ErrNoCash        = errors.New("not enough cash")
	ErrNoShares      = errors.New("not enough shares")
	ErrOverflow      = errors.New("number too large")
	ErrBadAmount     = errors.New("amount must not be negative")
)

// Balance is an amount split into what can be used and what is reserved by
// waiting orders.
type Balance struct {
	Free   int64 `json:"free"`
	Locked int64 `json:"locked"`
}

// Total is everything owned.
func (b Balance) Total() int64 { return b.Free + b.Locked }

// Account holds one owner's cash and their shares of each symbol.
type Account struct {
	ID     uint64
	Cash   Balance
	Shares []Balance
}

// Ledger holds all accounts. It is not safe for use by several goroutines;
// the engine goroutine is its only user.
type Ledger struct {
	symbols  int
	accounts map[uint64]*Account
	// Everything ever handed out. The sum of all balances must always match,
	// and because these fit in an int64 no single balance can overflow.
	issuedCash   int64
	issuedShares []int64
}

// New makes an empty ledger for a number of symbols.
func New(symbols int) *Ledger {
	return &Ledger{symbols: symbols, accounts: map[uint64]*Account{}, issuedShares: make([]int64, symbols)}
}

// Mul multiplies two non-negative numbers and reports overflow.
func Mul(a, b int64) (int64, error) {
	if a < 0 || b < 0 {
		return 0, ErrBadAmount
	}
	if a != 0 && b > math.MaxInt64/a {
		return 0, ErrOverflow
	}
	return a * b, nil
}

func add(a, b int64) (int64, error) {
	if a < 0 || b < 0 {
		return 0, ErrBadAmount
	}
	if a > math.MaxInt64-b {
		return 0, ErrOverflow
	}
	return a + b, nil
}

// Open creates an account with its starting cash and shares.
func (l *Ledger) Open(id uint64, cash int64, shares []int64) error {
	bal := make([]Balance, l.symbols)
	if len(shares) != l.symbols {
		return fmt.Errorf("need %d share amounts, got %d", l.symbols, len(shares))
	}
	for i, s := range shares {
		bal[i].Free = s
	}
	return l.Restore(Account{ID: id, Cash: Balance{Free: cash}, Shares: bal})
}

// Restore adds an account with the given balances. Recovery uses it.
func (l *Ledger) Restore(a Account) error {
	if _, ok := l.accounts[a.ID]; ok {
		return ErrAccountExists
	}
	if len(a.Shares) != l.symbols {
		return fmt.Errorf("account %d has %d symbols, want %d", a.ID, len(a.Shares), l.symbols)
	}
	total, err := add(a.Cash.Free, a.Cash.Locked)
	if err != nil {
		return err
	}
	cash, err := add(l.issuedCash, total)
	if err != nil {
		return err
	}
	issued := make([]int64, l.symbols)
	for i, s := range a.Shares {
		if total, err = add(s.Free, s.Locked); err != nil {
			return err
		}
		if issued[i], err = add(l.issuedShares[i], total); err != nil {
			return err
		}
	}
	a.Shares = append([]Balance(nil), a.Shares...)
	l.accounts[a.ID] = &a
	l.issuedCash, l.issuedShares = cash, issued
	return nil
}

// Get returns a copy of an account.
func (l *Ledger) Get(id uint64) (Account, bool) {
	a, ok := l.accounts[id]
	if !ok {
		return Account{}, false
	}
	c := *a
	c.Shares = append([]Balance(nil), a.Shares...)
	return c, true
}

// FreeCash is the cash an account can still spend.
func (l *Ledger) FreeCash(id uint64) int64 {
	if a, ok := l.accounts[id]; ok {
		return a.Cash.Free
	}
	return 0
}

// All returns copies of every account, sorted by ID.
func (l *Ledger) All() []Account {
	out := make([]Account, 0, len(l.accounts))
	for id := range l.accounts {
		a, _ := l.Get(id)
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Len is the number of accounts.
func (l *Ledger) Len() int { return len(l.accounts) }

// Issued returns the total cash and shares ever handed out.
func (l *Ledger) Issued() (cash int64, shares []int64) {
	return l.issuedCash, append([]int64(nil), l.issuedShares...)
}

func lock(b *Balance, n int64, short error) error {
	if n < 0 {
		return ErrBadAmount
	}
	if b.Free < n {
		return short
	}
	b.Free -= n
	b.Locked += n
	return nil
}

// LockCash reserves cash for a waiting buy order.
func (l *Ledger) LockCash(id uint64, paise int64) error {
	a, ok := l.accounts[id]
	if !ok {
		return ErrNoAccount
	}
	return lock(&a.Cash, paise, ErrNoCash)
}

// UnlockCash gives reserved cash back.
func (l *Ledger) UnlockCash(id uint64, paise int64) error {
	a, ok := l.accounts[id]
	if !ok {
		return ErrNoAccount
	}
	return unlock(&a.Cash, paise, ErrNoCash)
}

// LockShares reserves shares for a sell order.
func (l *Ledger) LockShares(id uint64, symbol int, qty int64) error {
	a, ok := l.accounts[id]
	if !ok {
		return ErrNoAccount
	}
	return lock(&a.Shares[symbol], qty, ErrNoShares)
}

// UnlockShares gives reserved shares back.
func (l *Ledger) UnlockShares(id uint64, symbol int, qty int64) error {
	a, ok := l.accounts[id]
	if !ok {
		return ErrNoAccount
	}
	return unlock(&a.Shares[symbol], qty, ErrNoShares)
}

func unlock(b *Balance, n int64, short error) error {
	if n < 0 {
		return ErrBadAmount
	}
	if b.Locked < n {
		return short
	}
	b.Locked -= n
	b.Free += n
	return nil
}

// Trade is one exchange of shares for cash.
type Trade struct {
	Buyer, Seller uint64
	Symbol        int
	Qty, Price    int64
	// LockedPrice is what the buyer reserved per share. Anything above Price
	// is given back at once. Zero means nothing was reserved (a market buy),
	// so the cost comes from free cash.
	LockedPrice int64
}

// Settle moves cash to the seller and locked shares to the buyer.
func (l *Ledger) Settle(t Trade) error {
	buyer, ok := l.accounts[t.Buyer]
	if !ok {
		return ErrNoAccount
	}
	seller, ok := l.accounts[t.Seller]
	if !ok {
		return ErrNoAccount
	}
	cost, err := Mul(t.Price, t.Qty)
	if err != nil {
		return err
	}
	if seller.Shares[t.Symbol].Locked < t.Qty {
		return ErrNoShares
	}
	if t.LockedPrice > 0 {
		reserved, err := Mul(t.LockedPrice, t.Qty)
		if err != nil {
			return err
		}
		if reserved < cost || buyer.Cash.Locked < reserved {
			return ErrNoCash
		}
		buyer.Cash.Locked -= reserved
		buyer.Cash.Free += reserved - cost
	} else {
		if buyer.Cash.Free < cost {
			return ErrNoCash
		}
		buyer.Cash.Free -= cost
	}
	seller.Cash.Free += cost
	seller.Shares[t.Symbol].Locked -= t.Qty
	buyer.Shares[t.Symbol].Free += t.Qty
	return nil
}

// Check verifies that no balance is negative and that nothing was created or
// destroyed.
func (l *Ledger) Check() error {
	var cash int64
	shares := make([]int64, l.symbols)
	for id, a := range l.accounts {
		if a.Cash.Free < 0 || a.Cash.Locked < 0 {
			return fmt.Errorf("account %d has negative cash %+v", id, a.Cash)
		}
		cash += a.Cash.Total()
		for i, s := range a.Shares {
			if s.Free < 0 || s.Locked < 0 {
				return fmt.Errorf("account %d has negative shares of symbol %d %+v", id, i, s)
			}
			shares[i] += s.Total()
		}
	}
	if cash != l.issuedCash {
		return fmt.Errorf("total cash is %d, but %d was issued", cash, l.issuedCash)
	}
	for i := range shares {
		if shares[i] != l.issuedShares[i] {
			return fmt.Errorf("total shares of symbol %d is %d, but %d was issued", i, shares[i], l.issuedShares[i])
		}
	}
	return nil
}
