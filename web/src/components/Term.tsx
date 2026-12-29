import { useId, useState, type ReactNode } from 'react'

const meanings = {
  bid: 'The highest price a buyer is offering right now.',
  ask: 'The lowest price a seller will accept right now.',
  spread: 'The gap between the best bid and the best ask. A small gap means it is cheap to trade.',
  limit: 'You choose the price. A buy never pays more, a sell never takes less. What cannot trade now waits in the order book.',
  market: 'Trades at once at the best prices available. Whatever cannot be filled is cancelled, it never waits.',
  book: 'Everyone still waiting to buy or sell. The best prices are in the middle, and longer bars mean more shares.',
  locked: 'Set aside for your waiting orders. It is free again when you cancel them.',
}

/** A word with an explanation on hover, keyboard focus or tap. */
export function Term({ name, children }: { name: keyof typeof meanings; children: ReactNode }) {
  const id = useId()
  const [open, setOpen] = useState(false)
  return (
    <span className="term" onMouseEnter={() => setOpen(true)} onMouseLeave={() => setOpen(false)}>
      <button
        type="button"
        aria-describedby={open ? id : undefined}
        onClick={() => setOpen(true)}
        onFocus={() => setOpen(true)}
        onBlur={() => setOpen(false)}
        onKeyDown={(e) => e.key === 'Escape' && setOpen(false)}
      >
        {children}
      </button>
      {open && (
        <span role="tooltip" id={id} className="tooltip">
          {meanings[name]}
        </span>
      )}
    </span>
  )
}
