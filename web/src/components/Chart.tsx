import {
  CandlestickSeries,
  ColorType,
  createChart,
  CrosshairMode,
  HistogramSeries,
  type IChartApi,
  type ISeriesApi,
  type UTCTimestamp,
} from 'lightweight-charts'
import { useEffect, useRef, useState } from 'react'
import { get, type Candle, type Trade } from '../api'
import { price } from '../money'
import { useStore } from '../store'

const intervals = { '10s': 10_000, '1m': 60_000, '5m': 300_000, '1h': 3_600_000 }
type Interval = keyof typeof intervals

const up = '#36c793'
const down = '#f2707b'

// The chart library only knows UTC, so times are moved to the local zone.
const local = (ms: number) => (ms / 1000 - new Date(ms).getTimezoneOffset() * 60) as UTCTimestamp

type Loaded = { candles: Candle[]; lastTrade: number; first: boolean }

export function Chart({ symbol }: { symbol: string }) {
  const { trades, epoch } = useStore()
  const [interval, setInterval] = useState<Interval>('1m')
  const [empty, setEmpty] = useState(false)
  const box = useRef<HTMLDivElement>(null)
  const chart = useRef<IChartApi>(null)
  const bars = useRef<ISeriesApi<'Candlestick'>>(null)
  const volume = useRef<ISeriesApi<'Histogram'>>(null)
  const data = useRef<Loaded>(null)

  useEffect(() => {
    const c = createChart(box.current!, {
      autoSize: true,
      layout: {
        background: { type: ColorType.Solid, color: 'transparent' },
        textColor: '#8a94a3',
        fontFamily: "'Hanken Grotesk Variable', sans-serif",
        fontSize: 12,
      },
      grid: { vertLines: { visible: false }, horzLines: { color: '#1b2028' } },
      crosshair: { mode: CrosshairMode.Normal, vertLine: { color: '#4b5564' }, horzLine: { color: '#4b5564' } },
      rightPriceScale: { borderVisible: false, scaleMargins: { top: 0.08, bottom: 0.24 } },
      timeScale: { borderVisible: false, timeVisible: true, rightOffset: 4, barSpacing: 9 },
      localization: { priceFormatter: (p: number) => price(Math.round(p)) },
    })
    chart.current = c
    bars.current = c.addSeries(CandlestickSeries, {
      upColor: up,
      downColor: down,
      wickUpColor: up,
      wickDownColor: down,
      borderVisible: false,
      priceFormat: { type: 'custom', minMove: 1, formatter: (p: number) => price(Math.round(p)) },
    })
    volume.current = c.addSeries(HistogramSeries, { priceScaleId: 'volume', priceFormat: { type: 'volume' }, lastValueVisible: false, priceLineVisible: false })
    c.priceScale('volume').applyOptions({ scaleMargins: { top: 0.84, bottom: 0 } })
    return () => c.remove()
  }, [])

  useEffect(() => {
    let current = true
    let again = 0
    data.current = null
    const load = () =>
      get<{ candles: Candle[]; lastTrade: number }>(`/api/candles/${symbol}?interval=${interval}`)
        .then((r) => {
          if (!current) return
          data.current = { ...r, first: true }
          draw(tradesRef.current)
        })
        .catch(() => {
          if (current) again = window.setTimeout(load, 2000)
        })
    void load()
    return () => {
      current = false
      clearTimeout(again)
    }
  }, [symbol, interval, epoch])

  function draw(live: Trade[]) {
    const d = data.current
    if (!d || !bars.current || !volume.current) return
    const length = intervals[interval]
    const touched = new Set<Candle>()
    for (const t of live.filter((t) => t.id > d.lastTrade).reverse()) {
      d.lastTrade = t.id
      const start = t.time - (t.time % length)
      let c = d.candles.at(-1)
      if (!c || c.start < start) {
        c = { start, open: t.price, high: t.price, low: t.price, close: t.price, volume: 0 }
        d.candles.push(c)
      }
      c.high = Math.max(c.high, t.price)
      c.low = Math.min(c.low, t.price)
      c.close = t.price
      c.volume += t.qty
      touched.add(c)
    }
    const bar = (c: Candle) => ({ time: local(c.start), open: c.open, high: c.high, low: c.low, close: c.close })
    const vol = (c: Candle) => ({ time: local(c.start), value: c.volume, color: c.close >= c.open ? '#36c79340' : '#f2707b40' })
    if (d.first) {
      d.first = false
      bars.current.setData(d.candles.map(bar))
      volume.current.setData(d.candles.map(vol))
      chart.current?.timeScale().scrollToRealTime()
    } else {
      for (const c of touched) {
        bars.current.update(bar(c))
        volume.current.update(vol(c))
      }
    }
    setEmpty(d.candles.length === 0)
  }

  const tradesRef = useRef(trades)
  useEffect(() => {
    tradesRef.current = trades
    draw(trades)
  }, [trades])

  return (
    <div className="chart">
      <div className="segments small" role="group" aria-label="Candle length">
        {(Object.keys(intervals) as Interval[]).map((i) => (
          <button key={i} aria-pressed={i === interval} onClick={() => setInterval(i)}>
            {i}
          </button>
        ))}
      </div>
      <div ref={box} className="chart-box" role="img" aria-label={`${symbol} price chart`} />
      {empty && <p className="chart-empty">The chart starts with the first trade.</p>}
    </div>
  )
}
