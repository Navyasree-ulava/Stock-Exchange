import { useEffect, useState, type FormEvent } from 'react'
import { ApiError, placeOrder, type Order, type OrderType, type Side } from '../api'
import { count, rupees, toPaise, toText } from '../money'
import { store, useStore } from '../store'
import { Term } from './Term'

const MAX_PRICE = 1_000_000_000
const MAX_QTY = 1_000_000

/** Says in words what happened to a new order. */
function outcome(o: Order): { tone: 'good' | 'bad' | 'plain'; text: string } {
  const did = o.side === 'buy' ? 'Bought' : 'Sold'
  const traded = o.filled > 0 ? `${did} ${count(o.filled)} for ${rupees(o.cost)}.` : ''
  if (o.status === 'filled') return { tone: 'good', text: traded }
  if (o.status === 'open') {
    const rest = o.qty - o.filled
    return { tone: o.filled ? 'good' : 'plain', text: `${traded} ${count(rest)} waiting at ${rupees(o.price)}.`.trim() }
  }
  const why: Record<string, string> = {
    no_liquidity: 'nobody else was waiting',
    out_of_cash: 'your cash ran out',
    self_trade: 'it would have traded with your own waiting order',
  }
  return { tone: 'bad', text: `${traded} ${count(o.cancelled)} cancelled because ${why[o.reason ?? ''] ?? 'they could not be filled'}.`.trim() }
}

/** What a market order would cost or bring in, using the visible book. */
function estimate(levels: Map<number, number>, side: Side, qty: number) {
  let left = qty
  let sum = 0
  for (const [p, q] of [...levels].sort((a, b) => (side === 'buy' ? a[0] - b[0] : b[0] - a[0]))) {
    const n = Math.min(left, q)
    sum += n * p
    left -= n
    if (left === 0) break
  }
  return { sum, filled: qty - left }
}

export function OrderForm({ symbol, picked }: { symbol: string; picked: { price: number } | null }) {
  const { account, bids, asks, tickers } = useStore()
  const [side, setSide] = useState<Side>('buy')
  const [type, setType] = useState<OrderType>('limit')
  const [priceText, setPriceText] = useState('')
  const [qtyText, setQtyText] = useState('')
  const [busy, setBusy] = useState<'' | 'sending' | 'retrying'>('')
  const [message, setMessage] = useState<{ tone: string; text: string } | null>(null)

  useEffect(() => {
    if (!picked) return
    setType('limit')
    setPriceText(toText(picked.price))
  }, [picked])
  useEffect(() => {
    setPriceText('')
    setMessage(null)
  }, [symbol])

  const paise = toPaise(priceText)
  const qty = /^\d{1,7}$/.test(qtyText) ? Number(qtyText) : 0
  const cash = account?.cash.free ?? 0
  const shares = account?.shares[symbol]?.free ?? 0
  const ticker = tickers.get(symbol)
  const against = side === 'buy' ? asks : bids
  const guess = type === 'market' ? estimate(against, side, qty) : null
  const total = guess ? guess.sum : (paise ?? 0) * qty

  function useShare(part: number) {
    if (side === 'sell') return setQtyText(String(Math.min(MAX_QTY, Math.floor(shares * part))))
    const each = type === 'limit' ? paise : ticker?.ask || null
    if (!each) return setMessage({ tone: 'bad', text: type === 'limit' ? 'Enter a price first.' : 'Nobody is selling right now.' })
    setQtyText(String(Math.min(MAX_QTY, Math.floor((cash * part) / each))))
  }

  function problem(): string | null {
    if (type === 'limit' && (paise === null || paise < 1 || paise > MAX_PRICE)) return 'Enter a price such as 98.50.'
    if (qty < 1 || qty > MAX_QTY) return 'Enter a whole number of shares, at least 1.'
    if (side === 'sell' && qty > shares) return `You have ${count(shares)} free ${symbol} shares to sell.`
    if (side === 'buy' && type === 'limit' && total > cash) return `This needs ${rupees(total)}, but you have ${rupees(cash)} free.`
    return null
  }

  async function submit(e: FormEvent) {
    e.preventDefault()
    if (busy) return
    const wrong = problem()
    if (wrong) return setMessage({ tone: 'bad', text: wrong })
    setBusy('sending')
    setMessage(null)
    try {
      const o = await placeOrder({ symbol, side, type, price: type === 'limit' ? paise! : 0, qty }, () => setBusy('retrying'))
      store.updateOrder(o)
      setMessage(outcome(o))
      setQtyText('')
    } catch (err) {
      setMessage({ tone: 'bad', text: err instanceof ApiError ? err.message : 'Something went wrong. Try again.' })
      if (err instanceof ApiError && err.status === 401) store.forget()
    } finally {
      setBusy('')
    }
  }

  return (
    <form className={`order-form ${side}`} onSubmit={submit} noValidate>
      <div className="segments sides" role="group" aria-label="Buy or sell">
        <button type="button" aria-pressed={side === 'buy'} onClick={() => setSide('buy')}>
          Buy
        </button>
        <button type="button" aria-pressed={side === 'sell'} onClick={() => setSide('sell')}>
          Sell
        </button>
      </div>
      <div className="types">
        <div className="segments small" role="group" aria-label="Order type">
          <button type="button" aria-pressed={type === 'limit'} onClick={() => setType('limit')}>
            Limit
          </button>
          <button type="button" aria-pressed={type === 'market'} onClick={() => setType('market')}>
            Market
          </button>
        </div>
        <Term name={type}>What is this?</Term>
      </div>

      {type === 'limit' ? (
        <label className="field">
          <span>{side === 'buy' ? 'Pay at most' : 'Sell for at least'}</span>
          <span className="input">
            <i>₹</i>
            <input
              name="price"
              inputMode="decimal"
              autoComplete="off"
              placeholder={ticker?.last ? toText(ticker.last) : '0.00'}
              value={priceText}
              onChange={(e) => setPriceText(e.target.value)}
            />
          </span>
        </label>
      ) : (
        <div className="field">
          <span>Price</span>
          <span className="input fixed">Best available</span>
        </div>
      )}
      <label className="field">
        <span>Shares</span>
        <span className="input">
          <input name="qty" inputMode="numeric" autoComplete="off" placeholder="0" value={qtyText} onChange={(e) => setQtyText(e.target.value)} />
        </span>
      </label>
      <div className="parts">
        {[0.25, 0.5, 1].map((p) => (
          <button key={p} type="button" onClick={() => useShare(p)}>
            {p === 1 ? 'All' : `${p * 100}%`}
          </button>
        ))}
      </div>

      <dl className="sums">
        <dt>{side === 'buy' ? 'Cash free' : `${symbol} free`}</dt>
        <dd>{side === 'buy' ? rupees(cash) : count(shares)}</dd>
        <dt>{type === 'market' ? 'About' : side === 'buy' ? 'Costs at most' : 'Brings at least'}</dt>
        <dd>{guess && qty > 0 && guess.filled < qty ? `${rupees(total)} for ${count(guess.filled)}` : rupees(total)}</dd>
      </dl>

      <button className={`button submit ${side}`} disabled={busy !== ''}>
        {busy === 'retrying' ? 'Checking with the exchange…' : busy ? 'Sending…' : `${side === 'buy' ? 'Buy' : 'Sell'} ${symbol}`}
      </button>
      <p className={`form-message ${message?.tone ?? ''}`} role="status" data-testid="form-message">
        {message?.text}
      </p>
    </form>
  )
}
