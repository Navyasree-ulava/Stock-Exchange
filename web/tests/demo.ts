// Records the demo video and the README picture: node tests/demo.ts
// Needs "npx playwright install ffmpeg" once.
import { chromium, type Page } from '@playwright/test'
import { copyFileSync, mkdirSync, rmSync } from 'node:fs'
import path from 'node:path'
import { root, Server, signUp } from './server.ts'

const docs = path.join(root, 'docs')
const temp = path.join(root, 'tmp', 'video')
mkdirSync(docs, { recursive: true })
const server = new Server(['-bot-pace', '250ms'])
await server.start()
const browser = await chromium.launch({ channel: process.env.CI ? undefined : 'chrome' })

async function say(page: Page, text: string, ms: number) {
  await page.evaluate((t) => {
    let box = document.getElementById('caption')
    if (!box) {
      box = document.createElement('div')
      box.id = 'caption'
      box.style.cssText =
        'position:fixed;z-index:99;left:50%;bottom:26px;translate:-50%;padding:13px 24px;border-radius:10px;background:#eef1f5;color:#0b0d11;font-size:20px;font-weight:620;box-shadow:0 12px 40px #000a'
      document.body.append(box)
    }
    box.textContent = t
  }, text)
  await page.waitForTimeout(ms)
}

try {
  const size = { width: 1360, height: 850 }
  const warm = await browser.newPage()
  await signUp(warm, server.url, 'early_bird')
  await warm.waitForTimeout(25_000) // let the robots draw some candles
  await warm.close()

  const context = await browser.newContext({ viewport: size, recordVideo: { dir: temp, size } })
  const page = await context.newPage()
  await page.goto(server.url)
  await say(page, 'A stock exchange with pretend money and a real matching engine', 3000)
  await signUp(page, server.url, 'demo_user')
  await page.getByRole('button', { name: '10s' }).click()
  await say(page, 'Robots keep the market moving', 3000)

  await say(page, 'A market order trades at once', 1200)
  await page.getByRole('button', { name: 'Market', exact: true }).click()
  await page.getByLabel('Shares', { exact: true }).pressSequentially('25', { delay: 120 })
  await page.getByRole('button', { name: 'Buy NOVA' }).click()
  await page.waitForTimeout(2500)

  await say(page, 'A limit order waits for its price', 1200)
  await page.getByRole('button', { name: 'Limit', exact: true }).click()
  await page.getByLabel('Pay at most').pressSequentially('1100', { delay: 90 })
  await page.getByLabel('Shares', { exact: true }).pressSequentially('10', { delay: 120 })
  await page.getByRole('button', { name: 'Buy NOVA' }).click()
  await page.getByTestId('open-order').waitFor()
  await page.waitForTimeout(1500)
  await page.evaluate(() => document.getElementById('caption')?.remove())
  await page.screenshot({ path: path.join(docs, 'trading.png') })

  await server.kill()
  await say(page, 'Now the server is killed without warning', 3500)
  await server.start()
  await say(page, 'It starts again and rebuilds everything from its log', 1000)
  await page.getByTestId('status').getByText('Live').waitFor({ timeout: 30_000 })
  await page.waitForTimeout(2500)
  if ((await page.getByTestId('open-order').count()) !== 1) throw new Error('the waiting order is gone')
  await say(page, 'The page reconnected by itself, and the waiting order is still there', 3500)
  await page.getByRole('link', { name: 'Portfolio' }).click()
  await page.getByTestId('my-trade').first().waitFor()
  if (!(await page.getByTestId('holding-NOVA').textContent())?.includes('525')) throw new Error('shares are missing')
  await say(page, 'So are the 25 shares and the trade. Nothing was lost', 4000)
  await context.close()
  copyFileSync(await page.video()!.path(), path.join(docs, 'demo.webm'))
} finally {
  await browser.close()
  await server.remove()
  rmSync(temp, { recursive: true, force: true })
}
