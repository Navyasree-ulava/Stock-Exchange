// Takes pictures of every page with the robots running: node tests/look.ts <folder>
import { chromium } from '@playwright/test'
import path from 'node:path'
import { Server, signUp } from './server.ts'

const out = process.argv[2] ?? 'test-results'
const server = new Server(['-bot-pace', '60ms'])
await server.start()
const browser = await chromium.launch({ channel: process.env.CI ? undefined : 'chrome' })
try {
  const desk = await browser.newPage({ viewport: { width: 1440, height: 1010 } })
  const errors: string[] = []
  desk.on('console', (m) => m.type() === 'error' && errors.push(m.text()))
  desk.on('pageerror', (e) => errors.push(String(e)))
  await desk.goto(server.url)
  await desk.waitForTimeout(25_000)
  await desk.screenshot({ path: path.join(out, 'landing.png') })
  await signUp(desk, server.url, 'trader')
  await desk.getByLabel('Pay at most').fill('1190')
  await desk.getByLabel('Shares', { exact: true }).fill('12')
  await desk.getByRole('button', { name: 'Buy NOVA' }).click()
  await desk.getByRole('button', { name: '10s' }).click()
  await desk.getByRole('button', { name: 'Market', exact: true }).click()
  await desk.getByLabel('Shares', { exact: true }).fill('40')
  await desk.getByRole('button', { name: 'Buy NOVA' }).click()
  await desk.waitForTimeout(1500)
  await desk.screenshot({ path: path.join(out, 'trade.png') })
  await desk.goto(`${server.url}/portfolio`)
  await desk.waitForTimeout(800)
  await desk.screenshot({ path: path.join(out, 'portfolio.png') })
  const phone = await browser.newPage({ viewport: { width: 375, height: 780 }, deviceScaleFactor: 2 })
  await signUp(phone, server.url, 'phone')
  await phone.waitForTimeout(800)
  await phone.screenshot({ path: path.join(out, 'phone.png'), fullPage: true })
  await phone.getByRole('group', { name: 'Show' }).getByRole('button', { name: 'Book' }).click()
  await phone.screenshot({ path: path.join(out, 'phone-book.png'), fullPage: true })
  console.log('console errors:', errors)
} finally {
  await browser.close()
  await server.remove()
}
