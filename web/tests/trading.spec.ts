import { expect, order, test } from './server'

test('two windows trade with each other, with a partial fill and a cancel', async ({ person }) => {
  const [ravi, me] = [await person('ravi'), await person('mina')]

  await order(ravi, 'Sell', 10, '98')
  await expect(ravi.getByTestId('form-message')).toHaveText('10 waiting at ₹98.00.')
  await expect(me.getByTestId('ask')).toHaveText('98.001010') // price, shares, total

  await order(me, 'Buy', 6, '100')
  await expect(me.getByTestId('form-message')).toHaveText('Bought 6 for ₹588.00.')

  // Ravi sees it without doing anything: 6 sold and 4 still waiting.
  await expect(ravi.getByTestId('open-order')).toContainText('6 of 10')
  await expect(ravi.getByText('Sold 6 NOVA at ₹98.00')).toBeVisible()
  await expect(ravi.getByTestId('trade')).toHaveCount(1)
  await expect(me.getByTestId('trade')).toHaveCount(1)
  await expect(me.getByTestId('ask')).toHaveText('98.0044')

  await ravi.getByRole('button', { name: 'Cancel', exact: true }).click()
  await expect(ravi.getByTestId('open-order')).toHaveCount(0)
  await expect(me.getByTestId('ask')).toHaveCount(0)
  await ravi.getByRole('button', { name: 'Finished' }).click()
  await expect(ravi.getByTestId('finished-order')).toContainText('Partly filled, rest cancelled')

  await me.getByRole('link', { name: 'Portfolio' }).click()
  await expect(me.getByTestId('holding-NOVA')).toContainText('506')
  await expect(me.getByTestId('my-trade')).toContainText('Bought NOVA')
  await expect(me.getByText('₹9,99,412.00').first()).toBeVisible()
})

test('a buyer waits, then a market sell fills part of it', async ({ person }) => {
  const [buyer, seller] = [await person('buyer'), await person('seller')]
  await order(buyer, 'Buy', 5, '1200.50')
  await expect(seller.getByTestId('bid')).toHaveAttribute('data-price', '120050')
  await order(seller, 'Sell', 8)
  await expect(seller.getByTestId('form-message')).toHaveText('Sold 5 for ₹6,002.50. 3 cancelled because nobody else was waiting.')
  await expect(buyer.getByText('Bought 5 NOVA at ₹1200.50')).toBeVisible()
})

test('mistakes are explained before anything is sent', async ({ person }) => {
  const page = await person('newbie')
  const message = page.getByTestId('form-message')
  await order(page, 'Buy', 1, 'abc')
  await expect(message).toHaveText('Enter a price such as 98.50.')
  await order(page, 'Buy', 0, '98')
  await expect(message).toHaveText('Enter a whole number of shares, at least 1.')
  await order(page, 'Sell', 501, '98')
  await expect(message).toHaveText('You have 500 free NOVA shares to sell.')
  await order(page, 'Buy', 100, '20000')
  await expect(message).toContainText('This needs ₹20,00,000.00')
  await page.getByRole('button', { name: 'Spread' }).or(page.getByRole('button', { name: 'What is this?' })).first().focus()
  await expect(page.getByRole('tooltip')).toBeVisible()
})

test('the page reconnects after the server is killed, and nothing is lost', async ({ person, server }) => {
  const page = await person('survivor')
  await order(page, 'Buy', 7, '95')
  await expect(page.getByTestId('open-order')).toHaveCount(1)

  await server.kill()
  await expect(page.getByTestId('status')).toHaveText('Reconnecting')
  // This order is sent while the server is down, and must arrive exactly once.
  await order(page, 'Buy', 3, '94')
  await expect(page.getByRole('button', { name: 'Checking with the exchange…' })).toBeVisible()

  await server.start()
  await expect(page.getByTestId('status')).toHaveText('Live', { timeout: 20_000 })
  await expect(page.getByTestId('open-order')).toHaveCount(2)
  await expect(page.getByTestId('bid')).toHaveCount(2)
  await expect(page.getByTestId('bid').first()).toHaveAttribute('data-price', '9500')
  await page.reload()
  await expect(page.getByTestId('open-order')).toHaveCount(2)
})

test('a lost message makes the page ask for the full book', async ({ person, browser, server }) => {
  const other = await person('other')
  const page = await (await browser.newContext()).newPage()
  let lose = false
  let asked = 0
  await page.routeWebSocket('**/ws', (ws) => {
    const upstream = ws.connectToServer()
    ws.onMessage((m) => {
      asked++
      upstream.send(m)
    })
    upstream.onMessage((m) => {
      if (lose && String(m).includes('"delta"')) lose = false
      else ws.send(m)
    })
  })
  await page.goto(server.url)
  await order(other, 'Buy', 1, '90')
  await expect(page.getByTestId('bid')).toHaveCount(1)
  const before = asked
  lose = true
  await order(other, 'Buy', 2, '91')
  await expect.poll(() => lose).toBe(false)
  await order(other, 'Buy', 3, '92')
  await expect(page.getByTestId('bid')).toHaveCount(3)
  expect(asked).toBe(before + 1)
})

test('log out and back in', async ({ person }) => {
  const page = await person('back_again')
  await order(page, 'Buy', 1, '50')
  await expect(page.getByTestId('open-order')).toHaveCount(1)
  await page.getByRole('button', { name: 'Log out' }).click()
  await expect(page.getByRole('heading', { level: 1 })).toContainText('Learn how a stock market works')
  await page.goto(page.url() + 'trade/NOVA')
  await expect(page).toHaveURL(/login/)
  await page.getByLabel('Username').fill('back_again')
  await page.getByLabel('Password').fill('wrong password')
  await page.getByRole('button', { name: 'Log in' }).click()
  await expect(page.getByRole('alert')).toHaveText('Wrong username or password.')
  await page.getByLabel('Password').fill('a good password')
  await page.getByRole('button', { name: 'Log in' }).click()
  await expect(page.getByTestId('open-order')).toHaveCount(1)
})

test.describe('on a phone', () => {
  test.use({ viewport: { width: 375, height: 740 }, contextOptions: { viewport: { width: 375, height: 740 }, hasTouch: true, isMobile: true } })

  test('everything can be reached and nothing is cut off', async ({ person }) => {
    const page = await person('phone')
    await order(page, 'Sell', 2, '101')
    const show = page.getByRole('group', { name: 'Show' })
    await show.getByRole('button', { name: 'Book' }).tap()
    await expect(page.getByTestId('ask')).toBeVisible()
    await page.getByTestId('ask').tap() // picking a price goes back to the form
    await expect(page.getByLabel('Sell for at least')).toHaveValue('101.00')
    await show.getByRole('button', { name: 'Orders' }).tap()
    await page.getByRole('button', { name: 'Cancel', exact: true }).tap()
    await expect(page.getByTestId('open-order')).toHaveCount(0)
    for (const path of ['/trade/NOVA', '/portfolio']) {
      await page.goto(new URL(path, page.url()).href)
      await expect(page.locator('main')).toBeVisible()
      const overflow = await page.evaluate(() => document.documentElement.scrollWidth - innerWidth)
      expect(overflow, `${path} is wider than the screen`).toBeLessThanOrEqual(0)
    }
  })
})
