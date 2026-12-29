// Package api is the HTTP and WebSocket front door: accounts, orders, market
// data and limits. It holds no trading state of its own.
package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"math"
	"mime"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"stockexchange/internal/book"
	"stockexchange/internal/engine"
	"stockexchange/internal/feed"
	"stockexchange/internal/history"
	"stockexchange/internal/ledger"
	"stockexchange/internal/wire"
)

// What every new user starts with.
const (
	StartCash   = 100_000_000 // paise, which is ₹10,00,000
	StartShares = 500         // of each symbol
)

// FirstUserAccount separates people from robots. Accounts below it can never
// belong to someone who signed up.
const FirstUserAccount = 1 << 20

const (
	cookieName   = "session"
	sessionLife  = 7 * 24 * time.Hour
	engineWait   = 10 * time.Second
	maxBody      = 4 << 10
	maxPageSize  = 200
	maxWSPerUser = 20
)

// Config connects the API to the rest of the exchange.
type Config struct {
	Engine  *engine.Engine
	History *history.DB
	Hub     *feed.Hub
	Web     fs.FS // built website, may be nil
	Log     *slog.Logger

	SecureCookies bool // only send cookies over HTTPS
	NoLimits      bool // turn off rate limits, for load tests only
}

type server struct {
	Config
	orders, logins, general, sockets *limiter
	conns                            *counter
	sessions                         *sessionCache
	dummyHash                        string
}

// New returns the handler for the whole site.
func New(cfg Config) http.Handler {
	s := &server{Config: cfg, conns: newCounter(maxWSPerUser), sessions: newSessionCache(cfg.History), dummyHash: hashPassword("not a real password")}
	if !cfg.NoLimits {
		s.orders = newLimiter(20, 60)    // per account
		s.logins = newLimiter(0.2, 15)   // per address
		s.general = newLimiter(100, 300) // per address
		s.sockets = newLimiter(1, 30)    // per address
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.health)
	mux.HandleFunc("GET /ws", s.websocket)
	mux.HandleFunc("GET /api/symbols", s.symbols)
	mux.HandleFunc("GET /api/book/{symbol}", s.book)
	mux.HandleFunc("GET /api/trades/{symbol}", s.trades)
	mux.HandleFunc("GET /api/candles/{symbol}", s.candles)
	mux.HandleFunc("POST /api/signup", s.signup)
	mux.HandleFunc("POST /api/login", s.login)
	mux.HandleFunc("POST /api/logout", s.logout)
	mux.HandleFunc("GET /api/me", s.withUser(s.me))
	mux.HandleFunc("POST /api/orders", s.withUser(s.placeOrder))
	mux.HandleFunc("DELETE /api/orders/{id}", s.withUser(s.cancelOrder))
	mux.HandleFunc("GET /api/orders", s.withUser(s.orderHistory))
	mux.HandleFunc("GET /api/my/trades", s.withUser(s.myTrades))
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "There is nothing here.")
	})
	mux.Handle("/", website(cfg.Web))

	// Refuses requests that change something and come from another website.
	guard := http.NewCrossOriginProtection()
	return s.recover(s.headers(guard.Handler(s.limit(mux))))
}

func (s *server) headers(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; object-src 'none'; base-uri 'none'; frame-ancestors 'none'")
		if strings.HasPrefix(r.URL.Path, "/api/") {
			h.Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}

func (s *server) recover(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if e := recover(); e != nil {
				if e == http.ErrAbortHandler {
					panic(e)
				}
				s.Log.Error("request crashed", "path", r.URL.Path, "error", e)
				writeError(w, http.StatusInternalServerError, "internal", "Something went wrong on our side.")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func (s *server) limit(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.general.allow(address(r)) {
			tooMany(w)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		next.ServeHTTP(w, r)
	})
}

// address is the caller's IP address. Forwarding headers are ignored, because
// anyone can write whatever they like in them.
func address(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

type errorBody struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
	Order *wire.Order `json:"order,omitempty"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v) // a failure here means the caller has gone
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	var e errorBody
	e.Error.Code, e.Error.Message = code, message
	writeJSON(w, status, e)
}

func tooMany(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "1")
	writeError(w, http.StatusTooManyRequests, "too_many_requests", "Too many requests. Wait a moment and try again.")
}

func (s *server) engineError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, engine.ErrInvalid):
		message := strings.TrimPrefix(err.Error(), engine.ErrInvalid.Error()+": ")
		writeError(w, http.StatusBadRequest, "invalid", strings.ToUpper(message[:1])+message[1:]+".")
	case errors.Is(err, engine.ErrBusy):
		w.Header().Set("Retry-After", "1")
		writeError(w, http.StatusServiceUnavailable, "busy", "The exchange is busy. Your request was not accepted, so try again.")
	case errors.Is(err, engine.ErrHalted):
		writeError(w, http.StatusServiceUnavailable, "halted", "Trading has stopped because orders cannot be saved.")
	case errors.Is(err, engine.ErrClosed):
		writeError(w, http.StatusServiceUnavailable, "closed", "The exchange is restarting.")
	case errors.Is(err, engine.ErrUnknown):
		writeError(w, http.StatusGatewayTimeout, "unknown", "No answer in time. Send the same order ID again to find out what happened.")
	default:
		s.internal(w, err)
	}
}

func (s *server) internal(w http.ResponseWriter, err error) {
	if !errors.Is(err, context.Canceled) {
		s.Log.Error("request failed", "error", err)
	}
	writeError(w, http.StatusInternalServerError, "internal", "Something went wrong on our side.")
}

// readJSON reads a small, strict JSON body.
func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); ct != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, "not_json", "Send JSON.")
		return false
	}
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	err := d.Decode(v)
	if err == nil {
		if _, extra := d.Token(); extra != io.EOF {
			err = errors.New("more than one value")
		}
	}
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		writeError(w, http.StatusRequestEntityTooLarge, "too_large", "That request is too large.")
		return false
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_json", "That request could not be read. Prices and quantities must be whole numbers.")
		return false
	}
	return true
}

// ---- users ----

type credentials struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

var usernamePattern = regexp.MustCompile(`^[A-Za-z0-9_]{3,20}$`)

func (s *server) signup(w http.ResponseWriter, r *http.Request) {
	var c credentials
	if !readJSON(w, r, &c) {
		return
	}
	if !usernamePattern.MatchString(c.Username) {
		writeError(w, http.StatusBadRequest, "bad_username", "Use 3 to 20 letters, digits or underscores for the username.")
		return
	}
	if len(c.Password) < 8 || len(c.Password) > 128 {
		writeError(w, http.StatusBadRequest, "bad_password", "Use 8 to 128 characters for the password.")
		return
	}
	if !s.logins.allow(address(r)) {
		tooMany(w)
		return
	}
	// The account number is chosen and saved before the engine opens the
	// account. If we crash in between, the next login opens the same one.
	u := history.User{Username: c.Username, Password: hashPassword(c.Password), Account: newAccountID()}
	id, err := s.History.CreateUser(r.Context(), u)
	if errors.Is(err, history.ErrNameTaken) {
		writeError(w, http.StatusConflict, "name_taken", "That username is taken.")
		return
	}
	if err != nil {
		s.internal(w, err)
		return
	}
	u.ID = id
	s.startSession(w, r, u, http.StatusCreated)
}

// newAccountID is random, so deleting the user database can never hand an old
// account to a new user. It stays below 2^53, which JSON numbers can hold.
func newAccountID() uint64 {
	for {
		var b [8]byte
		rand.Read(b[:])
		if id := binary.LittleEndian.Uint64(b[:]) >> 12; id >= FirstUserAccount {
			return id
		}
	}
}

func (s *server) login(w http.ResponseWriter, r *http.Request) {
	var c credentials
	if !readJSON(w, r, &c) {
		return
	}
	if !s.logins.allow(address(r)) {
		tooMany(w)
		return
	}
	u, err := s.History.UserByName(r.Context(), c.Username)
	if err != nil && !errors.Is(err, history.ErrNotFound) {
		s.internal(w, err)
		return
	}
	hash := u.Password
	if err != nil {
		hash = s.dummyHash // take equally long, so timing does not reveal names
	}
	if len(c.Password) > 128 || !checkPassword(hash, c.Password) || err != nil {
		writeError(w, http.StatusUnauthorized, "bad_login", "Wrong username or password.")
		return
	}
	s.startSession(w, r, u, http.StatusOK)
}

func (s *server) startSession(w http.ResponseWriter, r *http.Request, u history.User, status int) {
	shares := make([]int64, len(engine.Symbols))
	for i := range shares {
		shares[i] = StartShares
	}
	ctx, cancel := context.WithTimeout(r.Context(), engineWait)
	defer cancel()
	// Opening an account that already exists does nothing.
	res, err := s.Engine.Submit(ctx, engine.Command{Kind: engine.OpenAccount, Account: u.Account, Cash: StartCash, Shares: shares})
	if err == nil && res.Reject != engine.Accepted {
		err = errors.New("the engine refused to open an account")
	}
	if errors.Is(err, engine.ErrHalted) && s.accountExists(ctx, u.Account) {
		err = nil // people may still log in and look
	}
	if err != nil {
		s.engineError(w, err)
		return
	}
	token := make([]byte, 32)
	rand.Read(token)
	hash := sha256.Sum256(token)
	expires := time.Now().Add(sessionLife)
	if err := s.History.CreateSession(r.Context(), hash[:], u.ID, expires); err != nil {
		s.internal(w, err)
		return
	}
	http.SetCookie(w, s.cookie(base64.RawURLEncoding.EncodeToString(token), expires))
	writeJSON(w, status, map[string]string{"username": u.Username})
}

func (s *server) accountExists(ctx context.Context, id uint64) (found bool) {
	exists := make(chan bool, 1)
	if s.Engine.Read(ctx, func(st *engine.State) { _, _, ok := st.Account(id); exists <- ok }) == nil {
		found = <-exists
	}
	return found
}

func (s *server) cookie(value string, expires time.Time) *http.Cookie {
	return &http.Cookie{Name: cookieName, Value: value, Path: "/", Expires: expires,
		HttpOnly: true, Secure: s.SecureCookies, SameSite: http.SameSiteStrictMode}
}

func (s *server) logout(w http.ResponseWriter, r *http.Request) {
	if hash, ok := sessionHash(r); ok {
		if err := s.sessions.end(r.Context(), hash); err != nil {
			s.internal(w, err)
			return
		}
		s.Hub.EndSession(hex.EncodeToString(hash))
	}
	http.SetCookie(w, s.cookie("", time.Unix(1, 0)))
	w.WriteHeader(http.StatusNoContent)
}

// sessionHash turns the cookie into what the database stores. Only the hash is
// stored, so a leaked database cannot be used to log in.
func sessionHash(r *http.Request) ([]byte, bool) {
	c, err := r.Cookie(cookieName)
	if err != nil {
		return nil, false
	}
	token, err := base64.RawURLEncoding.DecodeString(c.Value)
	if err != nil || len(token) != 32 {
		return nil, false
	}
	h := sha256.Sum256(token)
	return h[:], true
}

func (s *server) user(r *http.Request) (history.User, string, error) {
	hash, ok := sessionHash(r)
	if !ok {
		return history.User{}, "", history.ErrNotFound
	}
	u, err := s.sessions.get(r.Context(), hash)
	return u, hex.EncodeToString(hash), err
}

func (s *server) withUser(next func(http.ResponseWriter, *http.Request, history.User)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u, _, err := s.user(r)
		if errors.Is(err, history.ErrNotFound) {
			writeError(w, http.StatusUnauthorized, "not_logged_in", "Log in first.")
			return
		}
		if err != nil {
			s.internal(w, err)
			return
		}
		next(w, r, u)
	}
}

type meBody struct {
	Username string       `json:"username"`
	Seq      uint64       `json:"seq"`
	Account  wire.Account `json:"account"`
	Orders   []wire.Order `json:"orders"`
	Start    wire.Account `json:"start"` // what everyone begins with, to show profit
}

func (s *server) me(w http.ResponseWriter, r *http.Request, u history.User) {
	type view struct {
		body  meBody
		found bool
	}
	result := make(chan view, 1)
	ctx, cancel := context.WithTimeout(r.Context(), engineWait)
	defer cancel()
	err := s.Engine.Read(ctx, func(st *engine.State) {
		a, orders, ok := st.Account(u.Account)
		v := view{found: ok, body: meBody{Username: u.Username, Seq: st.Seq(), Account: wire.FromAccount(a), Orders: make([]wire.Order, len(orders))}}
		for i, o := range orders {
			v.body.Orders[i] = wire.FromOrder(o)
		}
		result <- v
	})
	if err != nil {
		s.engineError(w, err)
		return
	}
	v := <-result
	if !v.found { // signed up, but crashed before the account was opened
		writeError(w, http.StatusUnauthorized, "not_logged_in", "Log in again.")
		return
	}
	v.body.Start = wire.Account{}
	v.body.Start.Cash.Free = StartCash
	v.body.Start.Shares = map[string]ledger.Balance{}
	for _, sym := range engine.Symbols {
		v.body.Start.Shares[sym.Name] = ledger.Balance{Free: StartShares}
	}
	writeJSON(w, http.StatusOK, v.body)
}

// ---- orders ----

type orderRequest struct {
	ClientOrderID string `json:"clientOrderId"`
	Symbol        string `json:"symbol"`
	Side          string `json:"side"`
	Type          string `json:"type"`
	Price         int64  `json:"price"`
	Qty           int64  `json:"qty"`
}

var (
	sides = map[string]book.Side{"buy": book.Buy, "sell": book.Sell}
	types = map[string]book.Type{"limit": book.Limit, "market": book.Market}
)

var rejectMessages = map[engine.Reject]string{
	engine.NoCash:         "You do not have enough free cash for this order.",
	engine.NoShares:       "You do not have enough free shares for this order.",
	engine.TooManyOrders:  "You have too many waiting orders. Cancel some first.",
	engine.UnknownOrder:   "That order is not waiting any more.",
	engine.ClientIDReused: "That order ID was already used for a different order.",
	engine.NoAccount:      "Your account is not ready. Log in again.",
	engine.BadCommand:     "The exchange could not accept that.",
}

func rejected(w http.ResponseWriter, res engine.Result) {
	status := http.StatusUnprocessableEntity
	switch res.Reject {
	case engine.UnknownOrder:
		status = http.StatusNotFound
	case engine.ClientIDReused:
		status = http.StatusConflict
	}
	var e errorBody
	e.Error.Code, e.Error.Message = res.Reject.String(), rejectMessages[res.Reject]
	if res.Order.ID != 0 {
		o := wire.FromOrder(res.Order)
		e.Order = &o
	}
	writeJSON(w, status, e)
}

type orderResponse struct {
	Order     wire.Order `json:"order"`
	Duplicate bool       `json:"duplicate"`
}

func (s *server) placeOrder(w http.ResponseWriter, r *http.Request, u history.User) {
	if !s.orders.allow(strconv.FormatUint(u.Account, 10)) {
		tooMany(w)
		return
	}
	var req orderRequest
	if !readJSON(w, r, &req) {
		return
	}
	symbol, ok := engine.SymbolIndex(req.Symbol)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid", "Unknown symbol.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), engineWait)
	defer cancel()
	res, err := s.Engine.Submit(ctx, engine.Command{
		Kind: engine.PlaceOrder, Account: u.Account, ClientID: req.ClientOrderID, Symbol: symbol,
		Side: sides[req.Side], Type: types[req.Type], Price: req.Price, Qty: req.Qty,
	})
	if err != nil {
		s.engineError(w, err)
		return
	}
	if res.Reject != engine.Accepted {
		rejected(w, res)
		return
	}
	status := http.StatusCreated
	if res.Duplicate {
		status = http.StatusOK
	}
	writeJSON(w, status, orderResponse{wire.FromOrder(res.Order), res.Duplicate})
}

func (s *server) cancelOrder(w http.ResponseWriter, r *http.Request, u history.User) {
	if !s.orders.allow(strconv.FormatUint(u.Account, 10)) {
		tooMany(w)
		return
	}
	id, err := strconv.ParseUint(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid", "That is not an order number.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), engineWait)
	defer cancel()
	res, err := s.Engine.Submit(ctx, engine.Command{Kind: engine.CancelOrder, Account: u.Account, OrderID: id})
	if err != nil {
		s.engineError(w, err)
		return
	}
	if res.Reject != engine.Accepted {
		rejected(w, res)
		return
	}
	writeJSON(w, http.StatusOK, orderResponse{Order: wire.FromOrder(res.Order)})
}

// page reads the "before" and "limit" query values.
func page(r *http.Request, normal int) (before uint64, limit int) {
	before, err := strconv.ParseUint(r.URL.Query().Get("before"), 10, 63)
	if err != nil {
		before = math.MaxInt64
	}
	limit, err = strconv.Atoi(r.URL.Query().Get("limit"))
	if err != nil || limit < 1 {
		limit = normal
	}
	return before, limit
}

func (s *server) orderHistory(w http.ResponseWriter, r *http.Request, u history.User) {
	before, limit := page(r, 50)
	orders, err := s.History.Orders(r.Context(), u.Account, before, min(limit, maxPageSize))
	if err != nil {
		s.internal(w, err)
		return
	}
	out := make([]wire.Order, len(orders))
	for i, o := range orders {
		out[i] = wire.FromOrder(o)
	}
	writeJSON(w, http.StatusOK, map[string]any{"orders": out})
}

type myTrade struct {
	wire.Trade
	Symbol  string `json:"symbol"`
	OrderID uint64 `json:"orderId"`
}

func (s *server) myTrades(w http.ResponseWriter, r *http.Request, u history.User) {
	before, limit := page(r, 50)
	trades, err := s.History.AccountTrades(r.Context(), u.Account, before, min(limit, maxPageSize))
	if err != nil {
		s.internal(w, err)
		return
	}
	out := make([]myTrade, len(trades))
	for i, t := range trades {
		m := myTrade{Trade: wire.FromTrade(t), Symbol: engine.Symbols[t.Symbol].Name}
		// Here side means what this user did, not who arrived second.
		m.Side, m.OrderID = "sell", t.SellOrder
		if t.Buyer == u.Account {
			m.Side, m.OrderID = "buy", t.BuyOrder
		}
		out[i] = m
	}
	writeJSON(w, http.StatusOK, map[string]any{"trades": out})
}

// ---- market data ----

type symbolBody struct {
	Symbol    string `json:"symbol"`
	Company   string `json:"company"`
	Reference int64  `json:"reference"`
	Last      int64  `json:"last"`
}

func (s *server) symbols(w http.ResponseWriter, r *http.Request) {
	last := make(chan []int64, 1)
	ctx, cancel := context.WithTimeout(r.Context(), engineWait)
	defer cancel()
	err := s.Engine.Read(ctx, func(st *engine.State) {
		var l []int64
		for i := range engine.Symbols {
			l = append(l, st.LastPrice(i))
		}
		last <- l
	})
	if err != nil {
		s.engineError(w, err)
		return
	}
	prices := <-last
	out := make([]symbolBody, len(engine.Symbols))
	for i, sym := range engine.Symbols {
		out[i] = symbolBody{sym.Name, sym.Company, sym.Reference, prices[i]}
	}
	writeJSON(w, http.StatusOK, map[string]any{"symbols": out})
}

func pathSymbol(w http.ResponseWriter, r *http.Request) (int, bool) {
	i, ok := engine.SymbolIndex(r.PathValue("symbol"))
	if !ok {
		writeError(w, http.StatusNotFound, "unknown_symbol", "There is no such symbol.")
	}
	return i, ok
}

type bookBody struct {
	Symbol string       `json:"symbol"`
	Bids   []wire.Level `json:"bids"`
	Asks   []wire.Level `json:"asks"`
}

func (s *server) book(w http.ResponseWriter, r *http.Request) {
	symbol, ok := pathSymbol(w, r)
	if !ok {
		return
	}
	result := make(chan bookBody, 1)
	ctx, cancel := context.WithTimeout(r.Context(), engineWait)
	defer cancel()
	err := s.Engine.Read(ctx, func(st *engine.State) {
		result <- bookBody{engine.Symbols[symbol].Name, wire.FromLevels(st.Depth(symbol, book.Buy, 0)), wire.FromLevels(st.Depth(symbol, book.Sell, 0))}
	})
	if err != nil {
		s.engineError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, <-result)
}

func (s *server) trades(w http.ResponseWriter, r *http.Request) {
	symbol, ok := pathSymbol(w, r)
	if !ok {
		return
	}
	_, limit := page(r, 50)
	trades, err := s.History.Trades(r.Context(), symbol, min(limit, maxPageSize))
	if err != nil {
		s.internal(w, err)
		return
	}
	out := make([]wire.Trade, len(trades))
	for i, t := range trades {
		out[i] = wire.FromTrade(t)
	}
	writeJSON(w, http.StatusOK, map[string]any{"trades": out})
}

func (s *server) candles(w http.ResponseWriter, r *http.Request) {
	symbol, ok := pathSymbol(w, r)
	if !ok {
		return
	}
	interval, ok := history.Intervals[r.URL.Query().Get("interval")]
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid", "Interval must be 10s, 1m, 5m or 1h.")
		return
	}
	_, limit := page(r, 300)
	candles, last, err := s.History.Candles(r.Context(), symbol, interval, min(limit, 1000))
	if err != nil {
		s.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"candles": candles, "lastTrade": last})
}

func (s *server) health(w http.ResponseWriter, r *http.Request) {
	status := http.StatusOK
	if s.Engine.Halted() {
		status = http.StatusServiceUnavailable
	}
	writeJSON(w, status, map[string]any{
		"trading": !s.Engine.Halted(), "seq": s.Engine.Seq(), "batches": s.Engine.Batches(),
		"historySeq": s.History.Seq(), "viewers": s.Hub.Viewers(),
	})
}
