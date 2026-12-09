import { test, expect } from '@playwright/test'
import { execFileSync } from 'node:child_process'
import { createHmac, randomBytes, randomUUID } from 'node:crypto'
import { fileURLToPath } from 'node:url'
import { createServer as createTCPServer } from 'node:net'
import { createServer, type ViteDevServer } from 'vite'

const root = fileURLToPath(new URL('../../', import.meta.url))
const project = 'hooklane-web-test-' + randomUUID().slice(0, 8)
const key = randomBytes(32)
const env = {
  ...process.env, API_PORT: '0', POSTGRES_PORT: '0', REDIS_PORT: '0',
  POSTGRES_USER: 'verify', POSTGRES_DB: 'verify', POSTGRES_PASSWORD: randomBytes(24).toString('hex'),
  JWT_SIGNING_KEY: key.toString('base64'),
}
const tokenKey = 'hooklane.access_token'
let vite: ViteDevServer | undefined
let webOrigin: string
let apiOrigin: string

function compose(...args: string[]) {
  return execFileSync('docker', ['compose', '--env-file', '.env.example', '-p', project, ...args], {
    cwd: root, env, encoding: 'utf8', timeout: 300_000, stdio: ['ignore', 'pipe', 'inherit'],
  }).trim()
}

// 仅用此临时项目的随机密钥构造时间边界和已不存在账号的验收数据。
function fixtureToken(subject: string, expires: number) {
  const encode = (value: object) => Buffer.from(JSON.stringify(value)).toString('base64url')
  const data = encode({ alg: 'HS256', typ: 'JWT' }) + '.' + encode({ sub: subject, iat: expires - 900, exp: expires })
  return data + '.' + createHmac('sha256', key).update(data).digest('base64url')
}

test.beforeAll(async () => {
  test.setTimeout(360_000)
  // 自动发布的端口可能在容器重启后变化；为本次验收选择并固定同一个宿主机端口。
  const listener = createTCPServer()
  await new Promise<void>((resolve, reject) => {
    listener.once('error', reject)
    listener.listen(0, '127.0.0.1', resolve)
  })
  const slot = listener.address()
  await new Promise<void>((resolve, reject) => listener.close(err => err ? reject(err) : resolve()))
  if (!slot || typeof slot === 'string') throw new Error('未取得临时 API 端口')
  env.API_PORT = String(slot.port)
  compose('up', '-d', '--build', '--wait', '--wait-timeout', '120', 'api', 'postgres')
  apiOrigin = 'http://' + compose('port', 'api', '8080')
  vite = await createServer({
    logLevel: 'silent',
    server: { host: '127.0.0.1', port: 0, proxy: { '/v1': { target: apiOrigin } } },
  })
  await vite.listen()
  const address = vite.httpServer?.address()
  if (!address || typeof address === 'string') throw new Error('Vite 临时端口不可用')
  webOrigin = 'http://127.0.0.1:' + address.port
})

test.afterAll(async () => {
  try {
    await vite?.close()
  } finally {
    compose('down', '--volumes', '--rmi', 'local')
  }
})

test('登录、注册、恢复、服务离线、过期和退出', async ({ context }, info) => {
  let page = await context.newPage()
  let checks = 0
  let logins = 0
  const jwtText = /eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+/
  let leaked = false
  context.on('console', msg => { if (jwtText.test(msg.text())) leaked = true })
  context.on('request', req => {
    if (jwtText.test(req.url())) leaked = true
    const { pathname } = new URL(req.url())
    if (pathname === '/v1/auth/me') checks++
    if (pathname === '/v1/auth/login') logins++
  })
  await page.goto(webOrigin)
  const loginTitle = () => page.getByRole('heading', { name: '登录账户' })
  const account = () => page.getByRole('heading', { name: '账户信息' })
  const hasToken = () => page.evaluate(k => Boolean(localStorage.getItem(k)), tokenKey)
  await expect(loginTitle()).toBeVisible()
  expect(checks).toBe(0)
  await page.evaluate(k => {
    localStorage.setItem('unrelated', 'keep')
    localStorage.setItem(k, '')
  }, tokenKey)
  await page.reload()
  await expect(loginTitle()).toBeVisible()
  expect(checks).toBe(0)
  await page.screenshot({ path: info.outputPath('login.png') })

  const email = 'Alice@example.com'
  const password = randomBytes(18).toString('hex')
  await page.getByLabel('邮箱', { exact: true }).fill(email)
  await page.getByLabel('密码', { exact: true }).fill(password)
  await page.getByRole('button', { name: '登录账户' }).click()
  await expect(page.getByRole('alert')).toHaveText('邮箱或密码错误')
  await page.getByRole('button', { name: '注册', exact: true }).click()
  await expect(page.getByLabel('邮箱', { exact: true })).toHaveValue(email)
  await expect(page.getByLabel('密码', { exact: true })).toHaveValue('')
  await expect(page.getByRole('alert')).toHaveCount(0)
  await page.getByLabel('密码', { exact: true }).fill(password)
  await page.getByRole('button', { name: '注册账户' }).click()
  await expect(loginTitle()).toBeVisible()
  await expect(page.getByRole('status')).toHaveText('注册成功，请登录')
  await expect(page.getByLabel('邮箱', { exact: true })).toHaveValue(email.toLowerCase())
  await page.getByRole('button', { name: '注册', exact: true }).click()
  await page.getByLabel('密码', { exact: true }).fill(password)
  await page.getByRole('button', { name: '注册账户' }).click()
  await expect(page.getByRole('alert')).toHaveText('邮箱已注册')
  await page.getByRole('button', { name: '登录', exact: true }).click()
  await page.getByLabel('密码', { exact: true }).fill(password)
  const before = logins
  await page.locator('form').evaluate(form => {
    if (!(form instanceof HTMLFormElement)) throw new Error('未找到认证表单')
    form.requestSubmit()
    form.requestSubmit()
  })
  await expect(account()).toBeVisible()
  expect(logins).toBe(before + 1)
  expect(checks).toBe(1)
  await expect(page.getByText(email.toLowerCase(), { exact: true })).toBeVisible()
  const id = await page.locator('dd.mono').innerText()
  expect(await hasToken()).toBe(true)
  expect(jwtText.test(await page.locator('body').innerText())).toBe(false)
  expect(await page.evaluate(() => Object.keys(localStorage).sort())).toEqual([tokenKey, 'unrelated'])
  expect(await page.locator('time').getAttribute('datetime')).toBeTruthy()

  // 暂停传输以观察验证中状态，然后放行同一次真实 /me 请求。
  let resume!: () => void
  const wait = new Promise<void>(resolve => { resume = resolve })
  await page.route('**/v1/auth/me', async route => { await wait; await route.continue() }, { times: 1 })
  await page.reload({ waitUntil: 'domcontentloaded' })
  try {
    await expect(page.getByRole('heading', { name: '正在验证登录状态' })).toBeVisible()
    await expect(loginTitle()).toHaveCount(0)
    await expect(account()).toHaveCount(0)
  } finally { resume() }
  await expect(account()).toBeVisible()
  await page.close()
  page = await context.newPage()
  await page.goto(webOrigin)
  await expect(account()).toBeVisible()
  expect(checks).toBe(3)

  // 数据库故障返回真实 500；停止 API 后再验证代理无法连接时也能重试。
  compose('stop', 'postgres')
  const failure = page.waitForResponse(r => new URL(r.url()).pathname === '/v1/auth/me')
  await page.reload()
  expect((await failure).status()).toBe(500)
  const retry = () => page.getByRole('button', { name: '重试' })
  await expect(retry()).toBeVisible()
  expect(await hasToken()).toBe(true)
  compose('stop', 'api')
  await retry().click()
  await expect(retry()).toBeVisible()
  expect(await hasToken()).toBe(true)
  compose('up', '-d', '--wait', '--wait-timeout', '90', 'postgres', 'api')
  await page.route('**/v1/auth/me', route => route.abort('internetdisconnected'), { times: 1 })
  await retry().click()
  await expect(retry()).toBeVisible()
  expect(await hasToken()).toBe(true)
  await retry().click()
  await expect(account()).toBeVisible()

  const now = Math.floor(Date.now() / 1000)
  const absent = await fetch(apiOrigin + '/v1/auth/me', {
    headers: { Authorization: 'Bearer ' + fixtureToken(randomUUID(), now + 900) },
  })
  expect(absent.status).toBe(401)
  await page.evaluate(([k, value]) => localStorage.setItem(k, value), [tokenKey, fixtureToken(id, now - 60)])
  await page.reload()
  await expect(loginTitle()).toBeVisible()
  await expect(page.getByRole('status')).toHaveText('登录已过期，请重新登录')
  expect(await hasToken()).toBe(false)
  await page.getByLabel('邮箱', { exact: true }).fill(email)
  await page.getByLabel('密码', { exact: true }).fill(password)
  await page.getByRole('button', { name: '登录账户' }).click()
  await expect(account()).toBeVisible()
  await page.getByRole('button', { name: '退出登录' }).click()
  await expect(loginTitle()).toBeVisible()
  expect(await hasToken()).toBe(false)
  expect(await page.evaluate(() => localStorage.getItem('unrelated'))).toBe('keep')
  const countAfterLogout = checks
  await page.close()
  page = await context.newPage()
  await page.setViewportSize({ width: 375, height: 760 })
  await page.goto(webOrigin)
  await expect(loginTitle()).toBeVisible()
  await expect(page.getByRole('button', { name: '登录账户' })).toBeInViewport()
  expect(checks).toBe(countAfterLogout)
  expect(leaked || jwtText.test(compose('logs', '--no-color', 'api'))).toBe(false)
})
