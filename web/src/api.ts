export type Side = 'buy' | 'sell'
export type OrderType = 'limit' | 'market'
export type Balance = { free: number; locked: number }
export type Account = { cash: Balance; shares: Record<string, Balance> }
export type Order = {
  id: number
  clientOrderId: string
  symbol: string
  side: Side
  type: OrderType
  price: number
  qty: number
  filled: number
  cancelled: number
  cost: number
  status: 'open' | 'filled' | 'cancelled' | 'rejected'
  reason?: string
  createdAt: number
  updatedAt: number
}
export type Trade = { id: number; price: number; qty: number; side: Side; time: number }
export type MyTrade = Trade & { symbol: string; orderId: number }
export type Candle = { start: number; open: number; high: number; low: number; close: number; volume: number }
export type SymbolInfo = { symbol: string; company: string; reference: number; last: number }
export type Me = { username: string; seq: number; account: Account; orders: Order[]; start: Account }
export type NewOrder = { symbol: string; side: Side; type: OrderType; price: number; qty: number }

export class ApiError extends Error {
  constructor(
    readonly status: number, // 0 means no answer arrived
    readonly code: string,
    message: string,
  ) {
    super(message)
  }
}

async function request<T>(method: string, path: string, body?: unknown): Promise<T> {
  let res: Response
  let text: string
  try {
    res = await fetch(path, {
      method,
      headers: body === undefined ? undefined : { 'Content-Type': 'application/json' },
      body: body === undefined ? undefined : JSON.stringify(body),
      signal: AbortSignal.timeout(15_000),
    })
    text = await res.text()
  } catch {
    throw new ApiError(0, 'offline', 'The exchange cannot be reached. Check your connection and try again.')
  }
  let data: any = null
  try {
    data = text ? JSON.parse(text) : null
  } catch {
    // Not JSON, for example an error page from something in between.
  }
  if (!res.ok) {
    throw new ApiError(res.status, data?.error?.code ?? 'error', data?.error?.message ?? 'Something went wrong. Try again.')
  }
  return data as T
}

export const get = <T>(path: string) => request<T>('GET', path)

export const signup = (username: string, password: string) => request('POST', '/api/signup', { username, password })
export const login = (username: string, password: string) => request('POST', '/api/login', { username, password })
export const logout = () => request('POST', '/api/logout')
export const cancelOrder = (id: number) => request<{ order: Order }>('DELETE', `/api/orders/${id}`)

function newId(): string {
  const b = crypto.getRandomValues(new Uint8Array(16))
  return Array.from(b, (x) => x.toString(16).padStart(2, '0')).join('')
}

const pause = (ms: number) => new Promise((done) => setTimeout(done, ms))

/**
 * Places an order. If no clear answer arrives, the same order ID is sent again
 * until the exchange says what happened. The ID makes that safe: a repeat
 * never creates a second order.
 */
export async function placeOrder(order: NewOrder, onRetry: () => void): Promise<Order> {
  const body = { ...order, clientOrderId: newId() }
  for (let attempt = 0; ; attempt++) {
    try {
      return (await request<{ order: Order }>('POST', '/api/orders', body)).order
    } catch (e) {
      const unclear = e instanceof ApiError && (e.status === 0 || e.status >= 502) && e.code !== 'halted'
      if (!unclear || attempt >= 20) throw e
      onRetry()
      await pause(Math.min(300 * 1.5 ** attempt, 3000))
    }
  }
}
