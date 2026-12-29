import { useEffect, useState } from 'react'
import { get, type MyTrade } from '../api'
import { Link } from '../components/Link'
import { Term } from '../components/Term'
import { count, day, price, rupees } from '../money'
import { useStore } from '../store'

export function Portfolio() {
  const { account, me, symbols, tickers, epoch, finished } = useStore()
  const [trades, setTrades] = useState<MyTrade[] | null>(null)
  const newest = finished[0]?.id
  useEffect(() => {
    document.title = 'Portfolio · Stock Exchange'
  }, [])
  useEffect(() => {
    let current = true
    // History is written a moment after a trade, so give it that moment.
    const wait = setTimeout(
      () =>
        get<{ trades: MyTrade[] }>('/api/my/trades?limit=100')
          .then((r) => current && setTrades(r.trades))
          .catch(() => {}),
      trades ? 300 : 0,
    )
    return () => {
      current = false
      clearTimeout(wait)
    }
  }, [epoch, newest])

  if (!account || !me) return <p className="loading">Loading your portfolio…</p>

  const holdings = symbols.map((s) => {
    const each = tickers.get(s.symbol)?.last || s.last || s.reference
    const b = account.shares[s.symbol] ?? { free: 0, locked: 0 }
    const owned = b.free + b.locked
    return { ...s, each, owned, locked: b.locked, value: owned * each, start: (me.start.shares[s.symbol]?.free ?? 0) * each }
  })
  const cash = account.cash.free + account.cash.locked
  const total = cash + holdings.reduce((sum, h) => sum + h.value, 0)
  // Compared with holding the starting cash and shares and never trading.
  const profit = total - me.start.cash.free - holdings.reduce((sum, h) => sum + h.start, 0)

  return (
    <main className="portfolio">
      <section className="worth">
        <h1>{me.username}’s portfolio</h1>
        <p className="total" data-testid="total">
          {rupees(total)}
        </p>
        <p>
          <b className={profit < 0 ? 'down' : 'up'}>
            {profit > 0 ? '+' : ''}
            {rupees(profit)}
          </b>{' '}
          from trading, compared with keeping what you started with
        </p>
      </section>
      <section className="panel">
        <div className="panel-head">
          <h2>What you own</h2>
        </div>
        <div className="scroll">
          <table>
            <thead>
              <tr>
                <th>Name</th>
                <th>Amount</th>
                <th>
                  <Term name="locked">Locked</Term>
                </th>
                <th className="wide">Last price</th>
                <th>Value</th>
              </tr>
            </thead>
            <tbody>
              <tr>
                <td>
                  <b>Cash</b>
                </td>
                <td>{rupees(cash)}</td>
                <td>{account.cash.locked ? rupees(account.cash.locked) : '–'}</td>
                <td className="wide">–</td>
                <td>{rupees(cash)}</td>
              </tr>
              {holdings.map((h) => (
                <tr key={h.symbol} data-testid={`holding-${h.symbol}`}>
                  <td>
                    <Link href={`/trade/${h.symbol}`}>
                      <b>{h.symbol}</b>
                    </Link>{' '}
                    <span className="wide">{h.company}</span>
                  </td>
                  <td>{count(h.owned)}</td>
                  <td>{h.locked ? count(h.locked) : '–'}</td>
                  <td className="wide">{rupees(h.each)}</td>
                  <td>{rupees(h.value)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </section>
      <section className="panel">
        <div className="panel-head">
          <h2>Your trades</h2>
        </div>
        {trades?.length === 0 && <p className="empty">You have not traded yet. Your trades will be listed here.</p>}
        {trades && trades.length > 0 && (
          <div className="scroll">
            <table>
              <thead>
                <tr>
                  <th>Trade</th>
                  <th>Shares</th>
                  <th>Price</th>
                  <th className="wide">Total</th>
                  <th>When</th>
                </tr>
              </thead>
              <tbody>
                {trades.map((t) => (
                  <tr key={t.id} data-testid="my-trade">
                    <td>
                      <b className={t.side === 'buy' ? 'up' : 'down'}>{t.side === 'buy' ? 'Bought' : 'Sold'}</b> {t.symbol}
                    </td>
                    <td>{count(t.qty)}</td>
                    <td>{price(t.price)}</td>
                    <td className="wide">{rupees(t.price * t.qty)}</td>
                    <td>{day(t.time)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </section>
    </main>
  )
}
