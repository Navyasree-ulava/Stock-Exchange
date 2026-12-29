import { logout } from '../api'
import { rupees } from '../money'
import { go, usePath } from '../router'
import { store, useStore } from '../store'
import { Link } from './Link'

const labels = { live: 'Live', connecting: 'Connecting', offline: 'Reconnecting' }

export function Header() {
  const { me, account, status } = useStore()
  const path = usePath()

  async function leave() {
    try {
      await logout()
      store.forget()
      store.reconnectNow()
      go('/')
    } catch {
      store.toast('bad', 'Could not log out. Try again.')
    }
  }

  return (
    <header className="header">
      <Link href="/" className="brand" aria-label="Stock Exchange home">
        <img src="/icon.svg" alt="" width="26" height="26" />
        <span>Stock Exchange</span>
      </Link>
      {me && (
        <nav aria-label="Main">
          <Link href="/trade/NOVA" aria-current={path.startsWith('/trade') ? 'page' : undefined}>
            Trade
          </Link>
          <Link href="/portfolio" aria-current={path === '/portfolio' ? 'page' : undefined}>
            Portfolio
          </Link>
        </nav>
      )}
      <div className="header-end">
        <span className={`status ${status}`} data-testid="status">
          {labels[status]}
        </span>
        {me ? (
          <>
            <span className="header-cash" title="Cash you can spend">
              {account && rupees(account.cash.free)}
            </span>
            <span className="header-name">{me.username}</span>
            <button className="quiet" onClick={leave}>
              Log out
            </button>
          </>
        ) : (
          me === null && (
            <>
              <Link href="/login" className="button quiet">
                Log in
              </Link>
              <Link href="/signup" className="button primary">
                Sign up
              </Link>
            </>
          )
        )}
      </div>
    </header>
  )
}
