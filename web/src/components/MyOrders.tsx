import { useState } from 'react'
import { ApiError, cancelOrder, type Order } from '../api'
import { count, day, price, rupees } from '../money'
import { store, useStore } from '../store'

function result(o: Order): string {
  if (o.status === 'filled') return 'Filled'
  if (o.status === 'rejected') return o.reason === 'not_enough_cash' ? 'Refused, not enough cash' : o.reason === 'not_enough_shares' ? 'Refused, not enough shares' : 'Refused'
  if (o.status === 'open') return o.filled ? 'Partly filled' : 'Waiting'
  return o.filled ? 'Partly filled, rest cancelled' : 'Cancelled'
}

export function MyOrders() {
  const { open, finished } = useStore()
  const [tab, setTab] = useState<'open' | 'finished'>('open')
  const [cancelling, setCancelling] = useState<ReadonlySet<number>>(new Set())
  const waiting = [...open.values()].sort((a, b) => b.id - a.id)
  const list = tab === 'open' ? waiting : finished

  async function cancel(o: Order) {
    setCancelling((s) => new Set(s).add(o.id))
    try {
      store.updateOrder((await cancelOrder(o.id)).order)
    } catch (e) {
      store.toast('bad', e instanceof ApiError ? e.message : 'Could not cancel. Try again.')
      void store.loadMe() // it may have been filled in the meantime
    } finally {
      setCancelling((s) => {
        const next = new Set(s)
        next.delete(o.id)
        return next
      })
    }
  }

  return (
    <section className="panel orders" data-panel="orders">
      <div className="panel-head">
        <h2>My orders</h2>
        <div className="segments small" role="group" aria-label="Which orders">
          <button aria-pressed={tab === 'open'} onClick={() => setTab('open')}>
            Waiting {waiting.length > 0 && waiting.length}
          </button>
          <button aria-pressed={tab === 'finished'} onClick={() => setTab('finished')}>
            Finished
          </button>
        </div>
      </div>
      {list.length === 0 ? (
        <p className="empty">{tab === 'open' ? 'Nothing is waiting. A limit order that cannot trade at once will show up here.' : 'No finished orders yet.'}</p>
      ) : (
        <div className="scroll">
          <table>
            <thead>
              <tr>
                <th>Order</th>
                <th>Price</th>
                <th>Filled</th>
                <th className="wide">{tab === 'open' ? 'Placed' : 'Average'}</th>
                <th>{tab === 'open' ? <span className="hidden">Cancel</span> : 'Result'}</th>
              </tr>
            </thead>
            <tbody>
              {list.map((o) => (
                <tr key={o.id} data-testid={`${tab}-order`}>
                  <td>
                    <b className={o.side === 'buy' ? 'up' : 'down'}>{o.side === 'buy' ? 'Buy' : 'Sell'}</b> {o.symbol}
                  </td>
                  <td>{o.type === 'market' ? 'Market' : price(o.price)}</td>
                  <td>
                    {count(o.filled)} of {count(o.qty)}
                    <progress value={o.filled} max={o.qty} aria-hidden />
                  </td>
                  <td className="wide">{tab === 'open' ? day(o.createdAt) : o.filled ? rupees(Math.round(o.cost / o.filled)) : '–'}</td>
                  <td>
                    {tab === 'open' ? (
                      <button className="quiet" disabled={cancelling.has(o.id)} onClick={() => cancel(o)}>
                        Cancel
                      </button>
                    ) : (
                      result(o)
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </section>
  )
}
