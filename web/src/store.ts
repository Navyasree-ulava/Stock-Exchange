import { useSyncExternalStore } from 'react'
import { ApiError, get, type Account, type Me, type Order, type SymbolInfo, type Trade } from './api'

// All live data lives here, outside React. Messages change it straight away,
// but React is told at most once per screen frame. A burst of hundreds of
// messages therefore costs one redraw.

export type Ticker = { symbol: string; last: number; bid: number; ask: number }
export type Toast = { id: number; tone: 'good' | 'bad' | 'plain'; text: string }
type Levels = [price: number, qty: number][]
type Status = 'connecting' | 'live' | 'offline'

const KEEP_TRADES = 300
const KEEP_FINISHED = 200

class Store {
  status: Status = 'connecting'
  symbols: SymbolInfo[] = []
  tickers = new Map<string, Ticker>()

  symbol = 'NOVA'
  bids = new Map<number, number>()
  asks = new Map<number, number>()
  bookReady = false
  trades: Trade[] = [] // newest first
  /** Goes up whenever charts and lists should load everything again. */
  epoch = 0

  /** undefined while we do not know yet, null when logged out. */
  me: Me | null | undefined = undefined
  account: Account | null = null
  open = new Map<number, Order>()
  finished: Order[] = [] // newest first
  toasts: Toast[] = []

  private bookSeq = 0
  private accountSeq = 0
  private socket: WebSocket | null = null
  private attempts = 0
  private retry = 0
  private toastId = 0

  // ---- telling React ----
  private version = 0
  private frame = 0
  private listeners = new Set<() => void>()
  subscribe = (l: () => void) => {
    this.listeners.add(l)
    return () => this.listeners.delete(l)
  }
  snapshot = () => this.version
  changed = () => {
    this.frame ||= requestAnimationFrame(() => {
      this.frame = 0
      this.version++
      this.listeners.forEach((l) => l())
    })
  }

  // ---- connection ----
  start() {
    this.loadSymbols()
    void this.loadMe()
    this.connect()
    // Browsers can take minutes to notice a dead connection. Coming back
    // online or back to the tab is a good moment to check.
    window.addEventListener('online', () => this.reconnectNow())
    document.addEventListener('visibilitychange', () => {
      if (document.visibilityState === 'visible' && this.status !== 'live') this.reconnectNow()
    })
  }

  private async loadSymbols() {
    try {
      this.symbols = (await get<{ symbols: SymbolInfo[] }>('/api/symbols')).symbols
      this.changed()
    } catch {
      // Loaded again as soon as the connection is up.
    }
  }

  reconnectNow() {
    clearTimeout(this.retry)
    this.attempts = 0
    this.connect()
  }

  private connect() {
    const old = this.socket
    this.socket = null
    old?.close()
    const socket = new WebSocket(`${location.protocol === 'https:' ? 'wss' : 'ws'}://${location.host}/ws`)
    this.socket = socket
    socket.onopen = () => {
      if (socket !== this.socket) return
      this.attempts = 0
      this.status = 'live'
      this.askForBook()
      if (this.symbols.length === 0) void this.loadSymbols()
      // Anything may have happened while we were away.
      this.epoch++
      if (this.me !== null) void this.loadMe()
      this.changed()
    }
    socket.onmessage = (e) => {
      if (socket !== this.socket) return
      this.handle(JSON.parse(e.data))
      this.changed()
    }
    socket.onclose = () => {
      if (socket !== this.socket) return
      this.socket = null
      this.status = 'offline'
      this.changed()
      // Wait longer each time, with some randomness, so that all browsers do
      // not come back in the same instant after a restart.
      const wait = Math.min(500 * 2 ** this.attempts++, 8000) * (0.6 + Math.random() * 0.8)
      this.retry = window.setTimeout(() => this.connect(), wait)
    }
  }

  private askForBook() {
    this.bookReady = false
    if (this.socket?.readyState === WebSocket.OPEN) {
      this.socket.send(JSON.stringify({ type: 'subscribe', symbol: this.symbol }))
    }
  }

  watch(symbol: string) {
    if (symbol === this.symbol) return
    this.symbol = symbol
    this.bids.clear()
    this.asks.clear()
    this.trades = []
    this.askForBook()
    this.changed()
  }

  // ---- messages ----
  private handle(m: any) {
    switch (m.type) {
      case 'book':
        if (m.symbol !== this.symbol) return
        this.bids.clear()
        this.asks.clear()
        this.bookSeq = m.seq
        this.bookReady = true
        this.apply(m.bids, m.asks)
        return
      case 'delta':
        if (m.symbol !== this.symbol || !this.bookReady) return
        if (m.seq !== this.bookSeq + 1) {
          this.askForBook() // something went missing, so start from a full book
          return
        }
        this.bookSeq = m.seq
        this.apply(m.bids, m.asks)
        return
      case 'trades':
        if (m.symbol === this.symbol) this.addTrades(m.trades)
        return
      case 'tickers':
        for (const t of m.tickers as Ticker[]) this.tickers.set(t.symbol, t)
        return
      case 'orders':
        for (const o of m.orders as Order[]) this.updateOrder(o)
        return
      case 'account':
        if (m.seq >= this.accountSeq) {
          this.accountSeq = m.seq
          this.account = m.account
        }
        return
      case 'refresh':
        this.epoch++
        if (this.me) void this.loadMe()
        return
    }
  }

  private apply(bids: Levels, asks: Levels) {
    for (const [side, levels] of [
      [this.bids, bids],
      [this.asks, asks],
    ] as const) {
      for (const [p, q] of levels) {
        if (q === 0) side.delete(p)
        else side.set(p, q)
      }
    }
  }

  /** Adds trades in any order, without repeats. */
  addTrades(list: Trade[]) {
    const seen = new Set(this.trades.map((t) => t.id))
    const fresh = list.filter((t) => !seen.has(t.id))
    if (fresh.length === 0) return
    this.trades = [...fresh, ...this.trades].sort((a, b) => b.id - a.id).slice(0, KEEP_TRADES)
    this.changed()
  }

  // ---- my account ----
  async loadMe() {
    try {
      const me = await get<Me>('/api/me')
      if (this.me && this.me.username !== me.username) this.finished = []
      this.me = me
      if (me.seq >= this.accountSeq || this.account === null) {
        this.accountSeq = me.seq
        this.account = me.account
      }
      // Orders that finished while the answer was on its way stay finished.
      const done = new Set(this.finished.map((o) => o.id))
      const newer = this.open
      this.open = new Map()
      for (const o of me.orders) {
        const known = newer.get(o.id)
        if (!done.has(o.id)) this.open.set(o.id, known && known.filled > o.filled ? known : o)
      }
      const past = await get<{ orders: Order[] }>('/api/orders')
      for (const o of past.orders) this.finish(o)
      this.changed()
    } catch (e) {
      if (e instanceof ApiError && e.status === 401) {
        this.forget()
      }
      // For any other problem the next connection tries again.
    }
  }

  forget() {
    this.me = null
    this.account = null
    this.accountSeq = 0
    this.open = new Map()
    this.finished = []
    this.changed()
  }

  /** After logging in or out the connection must be made again as that user. */
  async switchUser() {
    this.me = undefined
    this.account = null
    this.accountSeq = 0
    this.open = new Map()
    this.finished = []
    await this.loadMe()
    this.reconnectNow()
  }

  updateOrder(o: Order) {
    const before = this.open.get(o.id)
    if (this.finished.some((f) => f.id === o.id)) return // an older message
    if (before && o.status === 'open' && o.filled < before.filled) return
    if (before && o.filled > before.filled) {
      const qty = o.filled - before.filled
      const average = Math.round((o.cost - before.cost) / qty)
      this.toast('good', `${o.side === 'buy' ? 'Bought' : 'Sold'} ${qty} ${o.symbol} at ₹${(average / 100).toFixed(2)}`)
    }
    if (o.status === 'open') this.open.set(o.id, o)
    else this.finish(o)
    this.changed()
  }

  private finish(o: Order) {
    this.open.delete(o.id)
    if (this.finished.some((f) => f.id === o.id)) return
    this.finished = [o, ...this.finished].sort((a, b) => b.id - a.id).slice(0, KEEP_FINISHED)
  }

  // ---- small messages ----
  toast(tone: Toast['tone'], text: string) {
    const id = ++this.toastId
    this.toasts = [...this.toasts.slice(-3), { id, tone, text }]
    this.changed()
    setTimeout(() => {
      this.toasts = this.toasts.filter((t) => t.id !== id)
      this.changed()
    }, 5000)
  }
}

export const store = new Store()

/** Redraws the calling component when live data changes. */
export function useStore(): Store {
  useSyncExternalStore(store.subscribe, store.snapshot)
  return store
}
