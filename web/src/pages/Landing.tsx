import { useEffect } from 'react'
import { Link } from '../components/Link'
import { OrderBook } from '../components/OrderBook'
import { rupees } from '../money'
import { store, useStore } from '../store'

export function Landing() {
  const { me, tickers, symbols } = useStore()
  useEffect(() => {
    document.title = 'Stock Exchange'
    store.watch('NOVA')
  }, [])
  const last = tickers.get('NOVA')?.last

  return (
    <main className="landing">
      <section className="hero">
        <div>
          <h1>Learn how a stock market works by trading in one.</h1>
          <p>
            Pretend money, made-up companies, and a real matching engine. Place an order and watch it wait, match and
            settle against other people and a few busy robots.
          </p>
          <div className="actions">
            {me ? (
              <Link href="/trade/NOVA" className="button primary">
                Go to trading
              </Link>
            ) : (
              <>
                <Link href="/signup" className="button primary">
                  Open an account
                </Link>
                <Link href="/login" className="button">
                  Log in
                </Link>
              </>
            )}
          </div>
        </div>
        <div className="panel live-book">
          <div className="panel-head">
            <h2>{symbols[0] ? `${symbols[0].symbol}, ${symbols[0].company}` : 'NOVA'}</h2>
            <b>{last ? rupees(last) : ''}</b>
          </div>
          <OrderBook depth={7} />
        </div>
      </section>
      <section className="rules">
        <div>
          <h2>Best price goes first</h2>
          <p>Sellers asking less and buyers offering more are matched before everyone else.</p>
        </div>
        <div>
          <h2>Then whoever came first</h2>
          <p>At the same price, orders wait in line. The trade happens at the price that was already waiting.</p>
        </div>
        <div>
          <h2>Confirmed means saved</h2>
          <p>Every order is on disk before you see it confirmed, so a crash does not lose it.</p>
        </div>
      </section>
    </main>
  )
}
