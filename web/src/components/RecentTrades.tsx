import { useEffect } from 'react'
import { get, type Trade } from '../api'
import { clock, count, price } from '../money'
import { store, useStore } from '../store'

/** Loads older trades whenever the symbol or connection changes. */
export function useTradeHistory(symbol: string) {
  const { epoch } = useStore()
  useEffect(() => {
    let current = true
    get<{ trades: Trade[] }>(`/api/trades/${symbol}?limit=60`)
      .then((r) => current && store.symbol === symbol && store.addTrades(r.trades))
      .catch(() => {}) // the next connection loads them again
    return () => {
      current = false
    }
  }, [symbol, epoch])
}

export function RecentTrades() {
  const { trades } = useStore()
  return (
    <div className="tape">
      <div className="level heads">
        <span>Price</span>
        <span>Shares</span>
        <span>Time</span>
      </div>
      {trades.length === 0 && <p className="empty">No trades yet. The first one will show up here.</p>}
      {trades.slice(0, 40).map((t) => (
        <div key={t.id} className="level" data-testid="trade">
          <span className={t.side === 'buy' ? 'up' : 'down'}>{price(t.price)}</span>
          <span>{count(t.qty)}</span>
          <span>{clock(t.time)}</span>
        </div>
      ))}
    </div>
  )
}
