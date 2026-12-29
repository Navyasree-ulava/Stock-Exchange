# Stock Exchange

A practice stock exchange with pretend money. People and robots place buy and sell orders, a matching engine pairs them up, and every order is on disk before it is confirmed.

![The trading screen](docs/trading.png)

[Watch the short demo](docs/demo.webm): trade, kill the server, start it again, nothing lost.

## Run it

You need [Go 1.27](https://go.dev/dl/) or newer and [Node.js 24](https://nodejs.org) or newer. There is no database server, Docker or C compiler to set up.

```
node run.mjs
```

Then open http://127.0.0.1:8080 and make an account. You start with ₹10,00,000 and 500 shares of each company. Open a second, private browser window to trade with yourself as another user. Stop with Ctrl+C.

Everything is saved in the `data` folder. Options go after the command, for example `node run.mjs -bots=false` to turn the robots off, or `-help` to list them all.

## How it works

```mermaid
flowchart LR
    B[Browser] -- HTTP --> A[API<br>login, limits]
    R[Robots] --> Q
    A --> Q[Queue]
    subgraph one goroutine
        L[1. Save to log<br>one sync per group] --> E[2. Match and move money] --> C[3. Confirm]
    end
    Q --> L
    E --> H[Live feed]
    E --> S[(SQLite<br>history, users)]
    H -- WebSocket --> B
```

- **One goroutine changes all state.** There are no locks, no two orders can spend the same money, and the same commands always give the same result.
- **Saved first, confirmed after.** While one group of orders is being synced to disk, the next one builds up. A single sync often covers many orders.
- **Recovery is a replay.** The log holds commands. On start, the newest snapshot is loaded and later commands are run again. A cut-off last record is removed. Damage anywhere else stops the server with a clear message.
- **Repeats are safe.** Every order has an ID chosen by the client. Sending it again, even after a restart, returns the first result.
- **Slow viewers cannot slow trading.** Live changes are numbered. A viewer that falls behind is disconnected, and one that misses a number asks for the full book.
- **Money is whole paise** in `int64`, never decimals.

| Folder | What is in it |
| --- | --- |
| `internal/book` | Order book and matching |
| `internal/ledger` | Cash and shares, free and locked |
| `internal/engine` | The goroutine, repeat protection, snapshots, recovery |
| `internal/wal` | The log on disk |
| `internal/history` | Trades, candles and users in SQLite |
| `internal/feed` | Live updates |
| `internal/api` | HTTP, WebSocket, login, limits |
| `internal/bots` | Simulated traders |
| `web` | React website and browser tests |
| `cmd` | The server, the load test and a tiny command-line demo |

### Rules for special cases

- A market order fills what it can and cancels the rest. A market buy also stops when the cash runs out.
- If you offered ₹100 and paid ₹98, the ₹2 are free again at once.
- An order that would trade with your own waiting order stops there, and the rest of it is cancelled.

## How it is tested

| Claim | Test |
| --- | --- |
| Matching is correct | 300,000 random actions give the same result as a second matcher that is slow and very simple |
| Money and shares are never created or lost | Six rules are checked after each of 200,000 random actions |
| Nothing confirmed is lost in a crash | The real server is killed 100 times under load. Every order is then sent again and compared, and the log is replayed from the start |
| Torn writes and damage are told apart | The log is cut at every byte of the last record, and every earlier byte is flipped |
| The website works | Browser tests with two windows trading, a killed server, a lost message and a phone-sized screen |

```
go test ./...                     all Go tests, under a minute
cd web && npx playwright test     browser tests, after npm run build (uses your installed Chrome)
```

## Speed

Measured on a laptop with an Intel i3-1315U (8 threads), 8 GB of memory, an SSD and Windows 11, with Go 1.27.5. The load test runs on the same laptop and competes for the same processor.

Orders are sent on a fixed timetable, even when the server is slow, and delays count from the planned moment. The mix is 70% limit orders, 10% market orders and 20% cancels. All of them are counted, including the 10% or so that are refused, for example because the order to cancel had just been filled. Refusals are saved to disk like everything else.

**The full path**, over HTTP with login, and saved to disk before every answer. Three rounds of 6 seconds per rate, worst round shown:

| Requests per second | p50 | p95 | p99 |
| ---: | ---: | ---: | ---: |
| 4,000 | 2.4 ms | 20.4 ms | 39.2 ms |
| **8,000** | **6.1 ms** | **23.2 ms** | **33.2 ms** |

Two of the three rounds also kept up with 12,000 per second (p99 of 34 and 50 ms), but the third did not, so 8,000 is the number to rely on.

**The engine alone**, which no user can get, because nothing is saved and there is no network: about 356,000 per second on one goroutine, with a p50 of 1.7 µs, a p95 of 7.1 µs and a p99 of 15.9 µs.

**The engine with saving to disk**, without HTTP: 40,000 per second with a p99 of 38 ms, one round. About 42 commands shared each disk sync.

**One slow part, found and fixed.** The profiler showed that every request looked up the login in SQLite. Recent logins are now kept in memory and removed at logout. Over 9 seconds at 8,000 requests per second:

| | Before | After |
| --- | ---: | ---: |
| Processor time for login lookups | 8.3 s | 0.55 s |
| Processor time for the whole server | 39.8 s | 29.1 s |

At 12,000 per second the p50 went from 7.7 and 10.8 ms to 4.9 and 4.4 ms, over two runs each. The p99 at 8,000 did not clearly change, as it depends mostly on the disk.

**Ten minutes alone with the robots**, at six times their normal pace: 58,541 commands, all six rules checked 595 times, and memory steady at 5.7 MB from the fifth minute on.

```
go run ./cmd/loadtest                         all speed tests
go run ./cmd/loadtest -mode http -rates 8000  one of them
go run ./cmd/loadtest -mode soak              ten minutes of robots
```

## Limits

- Killing the program is not the same as a power cut. After a kill the operating system still writes what it holds in memory. Orders are synced to disk before they are confirmed, which should cover a power cut too, but that was not tested.
- It is one server with one disk. If the disk is lost, so is the exchange.
- Repeat protection remembers every waiting order, but only the last 2,000 finished orders of each account.
- History is never trimmed, so with the robots on, `history.db` keeps growing.
- It serves plain HTTP on your own computer only. To put it on the internet, run it behind an HTTPS proxy with `-secure-cookies`. Limits per address would then see only the proxy's address.
- No real money, real prices, short selling, borrowing or fees.
