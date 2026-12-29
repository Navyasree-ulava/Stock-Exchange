import { useCallback, useEffect, useState } from 'react'
import { Chart } from '../components/Chart'
import { Link } from '../components/Link'
import { MyOrders } from '../components/MyOrders'
import { OrderBook } from '../components/OrderBook'
import { OrderForm } from '../components/OrderForm'
import { RecentTrades, useTradeHistory } from '../components/RecentTrades'
import { Term } from '../components/Term'
import { rupees } from '../money'
import { store, useStore } from '../store'

const panels = { form: 'Trade', book: 'Book', tape: 'Trades', orders: 'Orders' }

export function Trade({ symbol }: { symbol: string }) {
  const { symbols, tickers } = useStore()
  const [picked, setPicked] = useState<{ price: number } | null>(null)
  const [panel, setPanel] = useState<keyof typeof panels>('form') // small screens show one at a time
  useEffect(() => store.watch(symbol), [symbol])
  useEffect(() => {
    document.title = `${symbol} · Stock Exchange`
  }, [symbol])
  useTradeHistory(symbol)

  const pick = useCallback((price: number) => {
    setPicked({ price })
    setPanel('form')
  }, [])

  return (
    <main className="trade" data-show={panel}>
      <nav className="symbols" aria-label="Symbols">
        {symbols.map((s) => {
          const last = tickers.get(s.symbol)?.last || s.last
          return (
            <Link key={s.symbol} href={`/trade/${s.symbol}`} aria-current={s.symbol === symbol ? 'page' : undefined}>
              <b>{s.symbol}</b>
              <span className="company">{s.company}</span>
              <span className="last">{last ? rupees(last) : 'No trades'}</span>
            </Link>
          )
        })}
      </nav>
      <section className="panel chart-panel" aria-label="Chart">
        <Chart symbol={symbol} />
      </section>
      <div className="segments panels" role="group" aria-label="Show">
        {(Object.keys(panels) as (keyof typeof panels)[]).map((p) => (
          <button key={p} aria-pressed={p === panel} onClick={() => setPanel(p)}>
            {panels[p]}
          </button>
        ))}
      </div>
      <section className="panel" data-panel="book">
        <div className="panel-head">
          <h2>
            <Term name="book">Order book</Term>
          </h2>
        </div>
        <OrderBook onPick={pick} />
      </section>
      <section className="panel" data-panel="form" aria-label="New order">
        <OrderForm symbol={symbol} picked={picked} />
      </section>
      <section className="panel" data-panel="tape">
        <div className="panel-head">
          <h2>Recent trades</h2>
        </div>
        <RecentTrades />
      </section>
      <MyOrders />
    </main>
  )
}
