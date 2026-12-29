// Money is a whole number of paise everywhere. Text is turned into paise
// digit by digit, because decimal numbers such as 0.1 + 0.2 are not exact.

const whole = new Intl.NumberFormat('en-IN')

export function rupees(paise: number): string {
  const n = Math.abs(paise)
  const text = `₹${whole.format(Math.floor(n / 100))}.${String(n % 100).padStart(2, '0')}`
  return paise < 0 ? `−${text}` : text
}

/** A price without the rupee sign, for tight columns. */
export function price(paise: number): string {
  return rupees(paise).replace('₹', '')
}

export function count(n: number): string {
  return whole.format(n)
}

/** Turns "98.5" into 9850. Returns null when the text is not a valid price. */
export function toPaise(text: string): number | null {
  const m = /^(\d{1,9})(?:\.(\d{0,2}))?$/.exec(text.replaceAll(',', '').trim())
  if (!m) return null
  return Number(m[1]) * 100 + Number((m[2] ?? '').padEnd(2, '0'))
}

export function toText(paise: number): string {
  return `${Math.floor(paise / 100)}.${String(paise % 100).padStart(2, '0')}`
}

export function clock(ms: number): string {
  return new Date(ms).toLocaleTimeString('en-IN', { hour12: false })
}

export function day(ms: number): string {
  return new Date(ms).toLocaleString('en-IN', { day: 'numeric', month: 'short', hour: '2-digit', minute: '2-digit', hour12: false })
}
