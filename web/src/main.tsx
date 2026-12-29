import '@fontsource-variable/hanken-grotesk'
import { StrictMode, useEffect } from 'react'
import { createRoot } from 'react-dom/client'
import { Header } from './components/Header'
import { Auth } from './pages/Auth'
import { Landing } from './pages/Landing'
import { Portfolio } from './pages/Portfolio'
import { Trade } from './pages/Trade'
import { go, usePath } from './router'
import { store, useStore } from './store'
import './styles.css'

function Redirect({ to }: { to: string }) {
  useEffect(() => go(to, true), [to])
  return null
}

function Page() {
  const path = usePath()
  const { me, symbols } = useStore()
  const [, page, symbol] = path.split('/')
  const loggedIn = me != null

  if (page === '') return <Landing />
  if (page === 'login' || page === 'signup') {
    return loggedIn ? <Redirect to="/trade/NOVA" /> : <Auth key={page} mode={page} />
  }
  if (page === 'trade' || page === 'portfolio') {
    if (me === undefined) return <p className="loading">Loading your account…</p>
    if (me === null) return <Redirect to="/login" />
    if (page === 'portfolio') return <Portfolio />
    if (symbols.length > 0 && !symbols.some((s) => s.symbol === symbol)) return <Redirect to="/trade/NOVA" />
    return <Trade symbol={symbol || 'NOVA'} />
  }
  return <Redirect to="/" />
}

function Toasts() {
  const { toasts } = useStore()
  return (
    <div className="toasts" role="status" aria-live="polite">
      {toasts.map((t) => (
        <p key={t.id} className={`toast ${t.tone}`}>
          {t.text}
        </p>
      ))}
    </div>
  )
}

function App() {
  return (
    <>
      <Header />
      <Page />
      <Toasts />
    </>
  )
}

store.start()
createRoot(document.getElementById('root')!).render(
  <StrictMode>
    <App />
  </StrictMode>,
)
