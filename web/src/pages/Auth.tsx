import { useState, type FormEvent } from 'react'
import { ApiError, login, signup } from '../api'
import { Link } from '../components/Link'
import { go } from '../router'
import { store } from '../store'

export function Auth({ mode }: { mode: 'login' | 'signup' }) {
  const joining = mode === 'signup'
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')

  async function submit(e: FormEvent<HTMLFormElement>) {
    e.preventDefault()
    const form = new FormData(e.currentTarget)
    setBusy(true)
    setError('')
    try {
      await (joining ? signup : login)(String(form.get('username')).trim(), String(form.get('password')))
      await store.switchUser()
      go('/trade/NOVA')
    } catch (err) {
      setError(err instanceof ApiError ? err.message : 'Something went wrong. Try again.')
      setBusy(false)
    }
  }

  return (
    <main className="auth">
      <form className="panel" onSubmit={submit}>
        <h1>{joining ? 'Open an account' : 'Welcome back'}</h1>
        <p>{joining ? 'You start with ₹10,00,000 of pretend cash and 500 shares of each company.' : 'Your orders kept their place while you were away.'}</p>
        <label className="field">
          <span>Username</span>
          <span className="input">
            <input name="username" autoComplete="username" autoCapitalize="none" spellCheck={false} required minLength={3} maxLength={20} pattern="[A-Za-z0-9_]+" title="Letters, digits and underscores" autoFocus />
          </span>
        </label>
        <label className="field">
          <span>Password</span>
          <span className="input">
            <input name="password" type="password" autoComplete={joining ? 'new-password' : 'current-password'} required minLength={joining ? 8 : 1} maxLength={128} />
          </span>
          {joining && <small>At least 8 characters.</small>}
        </label>
        <button className="button primary submit" disabled={busy}>
          {joining ? 'Open account' : 'Log in'}
        </button>
        <p className="form-message bad" role="alert">
          {error}
        </p>
        <p className="switch">
          {joining ? 'Already have an account? ' : 'New here? '}
          <Link href={joining ? '/login' : '/signup'}>{joining ? 'Log in' : 'Open an account'}</Link>
        </p>
      </form>
    </main>
  )
}
