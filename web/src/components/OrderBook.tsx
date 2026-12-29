import { count, price, rupees } from '../money'
import { useStore } from '../store'
import { Term } from './Term'

type Row = { price: number; qty: number; total: number }

function rows(levels: Map<number, number>, bestFirst: (a: number, b: number) => number, limit: number): Row[] {
  let total = 0
  return [...levels.entries()]
    .sort((a, b) => bestFirst(a[0], b[0]))
    .slice(0, limit)
    .map(([p, qty]) => ({ price: p, qty, total: (total += qty) }))
}

type Props = { depth?: number; onPick?: (price: number) => void }

export function OrderBook({ depth = 10, onPick }: Props) {
  const { bids, asks, bookReady, symbol } = useStore()
  const buy = rows(bids, (a, b) => b - a, depth)
  const sell = rows(asks, (a, b) => a - b, depth)
  const most = Math.max(1, buy.at(-1)?.total ?? 0, sell.at(-1)?.total ?? 0)
  const spread = buy[0] && sell[0] ? sell[0].price - buy[0].price : null

  // A fixed number of rows, so that the page never jumps.
  const line = (row: Row | undefined, side: 'bid' | 'ask', key: number) =>
    row ? (
      <button
        key={key}
        className={`level ${side}`}
        data-testid={side}
        data-price={row.price}
        tabIndex={onPick ? 0 : -1}
        onClick={() => onPick?.(row.price)}
        title={onPick && 'Use this price'}
      >
        <i style={{ transform: `scaleX(${row.total / most})` }} />
        <span>{price(row.price)}</span>
        <span>{count(row.qty)}</span>
        <span>{count(row.total)}</span>
      </button>
    ) : (
      <div key={key} className="level" aria-hidden />
    )

  const slots = Array.from({ length: depth }, (_, i) => i)
  return (
    <div className="book" aria-label={`${symbol} order book`}>
      <div className="level heads">
        <span>Price</span>
        <span>Shares</span>
        <span>Total</span>
      </div>
      {slots.map((i) => line(sell[depth - 1 - i], 'ask', i))}
      <div className="spread" data-testid="spread">
        {buy[0] || sell[0] ? (
          <>
            <span>
              <Term name="bid">Bid</Term> <b className="up">{buy[0] ? price(buy[0].price) : 'none'}</b>
            </span>
            <span>
              <Term name="spread">Spread</Term> <b>{spread === null ? '–' : rupees(spread)}</b>
            </span>
            <span>
              <Term name="ask">Ask</Term> <b className="down">{sell[0] ? price(sell[0].price) : 'none'}</b>
            </span>
          </>
        ) : (
          <span>{bookReady ? 'Nobody is waiting to trade yet' : 'Loading the order book…'}</span>
        )}
      </div>
      {slots.map((i) => line(buy[i], 'bid', i))}
    </div>
  )
}
