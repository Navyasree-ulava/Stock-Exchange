import { test as base, expect, type Page } from '@playwright/test'
import { spawn, type ChildProcess } from 'node:child_process'
import { mkdtempSync, rmSync } from 'node:fs'
import { createServer } from 'node:net'
import { tmpdir } from 'node:os'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

export const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../..')
export const binary = path.join(root, 'bin', 'exchange-browser-test.exe')

/** One private exchange per test, with its own data and no robots. */
export class Server {
  readonly data = mkdtempSync(path.join(tmpdir(), 'exchange-browser-'))
  private port = 0
  private process?: ChildProcess
  private readonly extra: string[]
  constructor(extra: string[] = ['-bots=false']) {
    this.extra = extra
  }

  get url() {
    return `http://127.0.0.1:${this.port}`
  }

  async start() {
    this.port ||= await freePort()
    this.process = spawn(binary, ['-addr', `127.0.0.1:${this.port}`, '-data', this.data, '-no-limits', ...this.extra], { stdio: 'ignore' })
    for (let i = 0; i < 200; i++) {
      if (await fetch(`${this.url}/healthz`).then((r) => r.ok, () => false)) return
      await new Promise((r) => setTimeout(r, 50))
    }
    throw new Error('the server did not start')
  }

  /** Ends the program at once, like a crash. */
  async kill() {
    const p = this.process
    if (!p || p.exitCode !== null) return
    const ended = new Promise((r) => p.once('exit', r))
    p.kill('SIGKILL')
    await ended
  }

  async remove() {
    await this.kill()
    rmSync(this.data, { recursive: true, force: true, maxRetries: 10 })
  }
}

function freePort(): Promise<number> {
  return new Promise((resolve, reject) => {
    const s = createServer()
    s.once('error', reject)
    s.listen(0, '127.0.0.1', () => {
      const { port } = s.address() as { port: number }
      s.close(() => resolve(port))
    })
  })
}

type Fixtures = { server: Server; person: (name: string) => Promise<Page> }

export const test = base.extend<Fixtures>({
  server: async ({}, use) => {
    const server = new Server()
    await server.start()
    await use(server)
    await server.remove()
  },
  /** Opens a separate browser window and signs someone up. */
  person: async ({ browser, server, contextOptions }, use) => {
    const windows: { close(): Promise<void> }[] = []
    await use(async (name) => {
      const window = await browser.newContext(contextOptions)
      windows.push(window)
      const page = await window.newPage()
      await signUp(page, server.url, name)
      return page
    })
    for (const w of windows) await w.close()
  },
})

export async function signUp(page: Page, url: string, name: string) {
  await page.goto(`${url}/signup`)
  await page.getByLabel('Username').fill(name)
  await page.getByLabel('Password').fill('a good password')
  await page.getByRole('button', { name: 'Open account' }).click()
  await expect(page).toHaveURL(/\/trade\/NOVA/)
  await expect(page.getByTestId('status')).toHaveText('Live')
}

export async function order(page: Page, side: 'Buy' | 'Sell', qty: number, price?: string) {
  await page.getByRole('button', { name: side, exact: true }).click()
  await page.getByRole('button', { name: price ? 'Limit' : 'Market', exact: true }).click()
  if (price) await page.getByLabel(side === 'Buy' ? 'Pay at most' : 'Sell for at least').fill(price)
  await page.getByLabel('Shares', { exact: true }).fill(String(qty))
  await page.getByRole('button', { name: `${side} NOVA` }).click()
}

export { expect }
