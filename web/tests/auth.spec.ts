import { test, expect, type APIRequestContext, type Page } from '@playwright/test'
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
  const data = encode({ alg: 'HS256', typ: 'JWT' }) + '.' + encode({ sub: subject, iat: expires - 86_400, exp: expires })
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
  const id = await page.locator('.profile-card dd.mono > span').innerText()
  await context.grantPermissions(['clipboard-read', 'clipboard-write'], { origin: webOrigin })
  await page.getByRole('button', { name: '复制用户 ID' }).click()
  await expect(page.getByRole('status').filter({ hasText: '用户 ID 已复制。' })).toBeVisible()
  expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(id)
  await page.getByRole('button', { name: '关闭提示' }).click()
  await expect(page.getByText('用户 ID 已复制。', { exact: true })).toBeHidden()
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
    headers: { Authorization: 'Bearer ' + fixtureToken(randomUUID(), now + 86_400) },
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

test('创建组织、处理邀请、查看名单和移除成员', async ({ browser }, info) => {
  const a = await browser.newContext()
  const b = await browser.newContext()
  const alice = await a.newPage()
  const bob = await b.newPage()
  const emailA = 'owner-a@example.com'
  const emailB = 'member-b-with-a-long-email-address-for-the-mobile-layout@example.com'
  const orgA = '春雨工作室'
  const orgB = '星图小组'

  function card(page: Page, name: string) {
    return page.locator('.organisation-card').filter({ has: page.getByRole('heading', { name, exact: true }) })
  }

  async function signUp(page: Page, email: string) {
    const password = randomBytes(18).toString('hex')
    await page.goto(webOrigin)
    await page.getByRole('button', { name: '注册', exact: true }).click()
    await page.getByLabel('邮箱', { exact: true }).fill(email)
    await page.getByLabel('密码', { exact: true }).fill(password)
    await page.getByRole('button', { name: '注册账户' }).click()
    await expect(page.getByRole('status')).toHaveText('注册成功，请登录')
    await page.getByLabel('密码', { exact: true }).fill(password)
    await page.getByRole('button', { name: '登录账户' }).click()
    await expect(page.getByRole('heading', { name: '我的组织' })).toBeVisible()
  }

  async function create(page: Page, name: string) {
    const field = page.getByLabel('组织名称', { exact: true })
    await field.fill(name)
    await field.press('Enter')
    await expect(page.getByText(name, { exact: true })).toBeVisible()
    await expect(card(page, name).locator('.organisation-heading').getByText('创建者', { exact: true })).toBeVisible()
  }

  async function invite(page: Page, email: string) {
    const field = page.getByLabel('受邀人邮箱', { exact: true })
    if (!await field.isVisible()) await page.getByRole('button', { name: '邀请成员', exact: true }).click()
    await field.fill(email)
    const sent = page.waitForResponse(res => res.url().endsWith('/invites') && res.request().method() === 'POST')
    await page.getByRole('button', { name: '发送邀请', exact: true }).click()
    expect((await sent).status()).toBe(201)
  }

  async function respond(page: Page, organisation: string, inviter: string, accept: boolean) {
    const bell = page.getByRole('button', { name: /^通知/ })
    await bell.click()
    await expect(bell).toHaveAccessibleName(/1 条待处理邀请/)
    const panelTitle = page.getByRole('heading', { name: '组织邀请', exact: true })
    await expect(panelTitle).toBeVisible()
    const inbox = page.getByRole('region', { name: '组织邀请' })
    const item = inbox.getByRole('listitem').filter({ hasText: inviter }).filter({ hasText: organisation })
    await expect(item.locator('time').first()).toBeVisible()
    const done = page.waitForResponse(res => res.url().endsWith(accept ? '/accept' : '/decline'))
    await item.getByRole('button', { name: accept ? '接受' : '拒绝', exact: true }).click()
    expect((await done).status()).toBe(204)
    await expect(bell).toHaveAccessibleName(/0 条待处理邀请/)
    await expect(item).toHaveCount(0)
    if (await panelTitle.isVisible()) await bell.click()
  }

  try {
    await Promise.all([signUp(alice, emailA), signUp(bob, emailB)])
    const initialBell = alice.getByRole('button', { name: '通知（0 条待处理邀请）' })
    await expect(initialBell).toBeVisible()
    await expect(initialBell).toHaveText('通知')
    await create(alice, orgA)
    const recipient = alice.getByLabel('受邀人邮箱')
    await expect(recipient).toBeHidden()
    await alice.getByRole('button', { name: '邀请成员', exact: true }).click()
    const send = alice.getByRole('button', { name: '发送邀请' })
    await recipient.fill('unregistered@example.com')
    await send.click()
    await expect(alice.getByRole('alert')).toHaveText('该邮箱尚未注册。')
    await invite(alice, emailB)
    await expect(alice.getByRole('dialog', { name: '邀请成员' })).toBeHidden()
    await alice.getByRole('button', { name: '邀请成员', exact: true }).click()
    await recipient.fill(emailB)
    await send.click()
    await expect(alice.getByRole('alert')).toHaveText('该用户已有待处理的邀请。')
    await respond(bob, orgA, emailA, true)
    await expect(bob.getByText(orgA, { exact: true })).toBeVisible()
    await expect(card(bob, orgA).locator('.organisation-heading').getByText('成员', { exact: true })).toBeVisible()
    await expect(bob.getByRole('button', { name: '发送邀请', exact: true })).toHaveCount(0)
    await send.click()
    await expect(alice.getByRole('alert')).toHaveText('该用户已经是组织成员。')
    await expect(send).toBeEnabled()
    await recipient.press('Escape')
    await expect(alice.getByRole('dialog', { name: '邀请成员' })).toBeHidden()
    await create(bob, orgB)
    await invite(bob, emailA)
    const otherTab = await a.newPage()
    await otherTab.goto(webOrigin)
    const otherBell = otherTab.getByRole('button', { name: /^通知/ })
    await otherBell.click()
    await expect(otherBell).toHaveAccessibleName(/1 条待处理邀请/)
    await respond(alice, orgB, emailB, false)
    await otherTab.getByRole('button', { name: '接受', exact: true }).click()
    await expect(otherTab.getByRole('alert')).toHaveText('这条邀请已处理。')
    await expect(otherBell).toHaveAccessibleName(/0 条待处理邀请/)
    await otherTab.close()
    await alice.reload()
    await expect(alice.getByText(orgA, { exact: true })).toBeVisible()
    await expect(alice.getByText(orgB, { exact: true })).toHaveCount(0)
    const rows = compose('exec', '-T', 'postgres', 'psql', '-XAt', '-v', 'ON_ERROR_STOP=1', '-U', 'verify',
      '-d', 'verify', '-c', "SELECT i.status, EXISTS (SELECT 1 FROM organisation_members m WHERE m.organisation_id=i.organisation_id AND m.user_id=i.invitee_id) FROM organisation_invites i JOIN users u ON u.id=i.invitee_id WHERE u.email='owner-a@example.com'")
    expect(rows).toBe('declined|f')

    const ownerList = card(alice, orgA).getByRole('list', { name: '组织成员' })
    const memberList = card(bob, orgA).getByRole('list', { name: '组织成员' })
    for (const list of [ownerList, memberList]) {
      const members = list.getByRole('listitem')
      await expect(members).toHaveCount(2)
      await expect(members.nth(0)).toContainText(emailA)
      await expect(members.nth(0)).toContainText('创建者')
      await expect(members.nth(1)).toContainText(emailB)
      await expect(members.nth(1)).toContainText('成员')
    }
    await expect(memberList.getByRole('button', { name: '移除', exact: true })).toHaveCount(0)
    const remove = ownerList.getByRole('button', { name: '移除', exact: true })
    await expect(remove).toHaveCount(1)
    await alice.screenshot({ path: info.outputPath('organisations-desktop.png'), fullPage: true })
    await alice.setViewportSize({ width: 375, height: 812 })
    await expect(ownerList).toBeVisible()
    expect(await alice.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true)
    await alice.screenshot({ path: info.outputPath('organisations-mobile.png'), fullPage: true })
    const dialog = alice.getByRole('dialog', { name: '移除成员' })
    await remove.click()
    await expect(dialog).toContainText(emailB)
    await expect(dialog).toContainText(orgA)
    await expect(dialog.getByRole('button', { name: '取消', exact: true })).toBeFocused()
    await alice.keyboard.press('Escape')
    await expect(dialog).toBeHidden()
    await expect(remove).toBeFocused()
    await expect(ownerList.getByRole('listitem')).toHaveCount(2)
    await remove.click()
    const removed = alice.waitForResponse(res => res.request().method() === 'DELETE' && res.url().includes('/members/'))
    await dialog.getByRole('button', { name: '确认移除', exact: true }).click()
    expect((await removed).status()).toBe(204)
    await expect(ownerList.getByRole('listitem')).toHaveCount(1)
    await expect(ownerList).not.toContainText(emailB)
    await bob.reload()
    await expect(card(bob, orgB)).toBeVisible()
    await expect(card(bob, orgA)).toHaveCount(0)
  } finally {
    await Promise.all([a.close(), b.close()])
  }
})

// 用公开接口准备测试账号，再用真实凭据建立独立的浏览器会话。
async function account(request: APIRequestContext, email: string, password: string) {
  const data = { email, password }
  const registered = await request.post(apiOrigin + '/v1/auth/register', { data })
  expect(registered.status()).toBe(201)
  const login = await request.post(apiOrigin + '/v1/auth/login', { data })
  expect(login.status()).toBe(200)
  return { Authorization: 'Bearer ' + (await login.json()).access_token }
}
async function login(page: Page, email: string, password: string) {
  await page.goto(webOrigin)
  await page.getByLabel('邮箱', { exact: true }).fill(email)
  await page.getByLabel('密码', { exact: true }).fill(password)
  await page.getByRole('button', { name: '登录账户' }).click()
}

test('创建者管理项目、成员只读、组织切换及详情直达', async ({ browser, request }) => {
  const alice = await browser.newPage()
  const bob = await browser.newPage()
  const password = randomBytes(18).toString('hex')
  const emailA = 'alice-projects@example.com'
  const emailB = 'bob-projects@example.com'
  function enterProjects(page: Page, organisation: string) {
    return page.locator('.organisation-card').filter({ has: page.getByRole('heading', { name: organisation, exact: true }) })
      .getByRole('link', { name: '项目列表' }).click()
  }
  try {
    const [a, b] = await Promise.all([account(request, emailA, password), account(request, emailB, password)])
    const orgs = apiOrigin + '/v1/organisations'
    const first = await request.post(orgs, { headers: a, data: { name: '支付小组' } })
    const second = await request.post(orgs, { headers: b, data: { name: '结算小组' } })
    expect(first.status()).toBe(201)
    expect(second.status()).toBe(201)
    const orgA = (await first.json()).id
    const orgB = (await second.json()).id
    const invitation = await request.post(`${orgs}/${orgA}/invites`, { headers: a, data: { email: emailB } })
    expect(invitation.status()).toBe(201)
    const accepted = await request.post(apiOrigin + '/v1/me/organisation-invites/' + (await invitation.json()).id + '/accept', { headers: b })
    expect(accepted.status()).toBe(204)

    await Promise.all([login(alice, emailA, password), login(bob, emailB, password)])
    await enterProjects(alice, '支付小组')
    await expect(alice.getByText('暂无项目', { exact: true })).toBeVisible()
    const name = alice.getByLabel('项目名称', { exact: true })
    const create = alice.getByRole('button', { name: '创建项目', exact: true })
    await name.fill('支付测试')
    await create.click()
    const project = alice.getByRole('link', { name: '支付测试', exact: true })
    await expect(project).toBeVisible()
    await name.fill('支付测试')
    await create.click()
    await expect(alice.getByText('本组织已存在同名项目', { exact: true })).toBeVisible()
    await expect(name).toHaveValue('支付测试')
    const otherProject = await request.post(`${orgs}/${orgA}/projects`, { headers: a, data: { name: '月末核对' } })
    expect(otherProject.status()).toBe(201)
    await alice.getByRole('button', { name: '改名', exact: true }).click()
    const renameDialog = alice.getByRole('dialog', { name: '项目改名' })
    const newName = renameDialog.getByLabel('新项目名称')
    await newName.fill('月末核对')
    const conflict = alice.waitForResponse(res => res.request().method() === 'PATCH' && res.url().includes('/projects/'))
    await alice.getByRole('button', { name: '保存名称' }).click()
    expect((await conflict).status()).toBe(409)
    await expect(newName).toHaveValue('月末核对')
    await expect(renameDialog.getByRole('alert')).toHaveText('本组织已存在同名项目')
    await newName.fill('支付生产')
    await alice.getByRole('button', { name: '保存名称' }).click()
    await alice.getByRole('link', { name: '支付生产', exact: true }).click()
    const detail = alice.url()
    expect(new URL(detail).pathname).toMatch(new RegExp('^/organisations/' + orgA + '/projects/[0-9a-f-]{36}$'))
    await alice.reload()
    await expect(alice.getByRole('heading', { name: '支付生产', exact: true })).toBeVisible()
    await alice.getByRole('button', { name: '改名', exact: true }).click()
    await expect(newName).toHaveValue('支付生产')
    await renameDialog.getByRole('button', { name: '取消' }).click()
    await expect(renameDialog).toBeHidden()
    await expect(alice.getByText(new URL(detail).pathname.split('/').pop()!, { exact: true })).toBeVisible()

    await enterProjects(bob, '支付小组')
    await expect(bob.getByRole('link', { name: '支付生产', exact: true })).toBeVisible()
    await expect(bob.getByRole('button', { name: '创建项目' })).toHaveCount(0)
    await expect(bob.getByRole('button', { name: '改名' })).toHaveCount(0)
    await bob.goto(detail)
    await expect(bob.getByRole('heading', { name: '支付生产' })).toBeVisible()
    await expect(bob.getByRole('button', { name: '改名' })).toHaveCount(0)
    await bob.getByRole('link', { name: '返回组织列表' }).click()
    await enterProjects(bob, '结算小组')
    await expect(bob.getByText('暂无项目', { exact: true })).toBeVisible()
    await expect(bob.getByRole('link', { name: '支付生产' })).toHaveCount(0)
    await expect(bob.getByRole('button', { name: '创建项目' })).toBeVisible()
    await bob.goto(detail.replace(orgA, orgB))
    await expect(bob.getByText(/不存在或不可访问/)).toBeVisible()
    await bob.setViewportSize({ width: 375, height: 812 })
    const back = bob.getByRole('link', { name: '返回组织列表' })
    await expect(back).toBeInViewport()
    expect((await back.boundingBox())?.height).toBeGreaterThanOrEqual(44)
    await bob.getByRole('button', { name: /^通知/ }).focus()
    await bob.keyboard.press('Tab')
    await expect(back).toBeFocused()
    await bob.keyboard.press('Enter')
    await expect(bob.getByRole('heading', { name: '我的组织' })).toBeVisible()
  } finally {
    await Promise.all([alice.close(), bob.close()])
  }
})

test('端点创建与编辑、停用恢复、成员只读及项目切换', async ({ browser, request }) => {
  const owner = await browser.newPage()
  const member = await browser.newPage()
  const password = randomBytes(18).toString('hex')
  const ownerEmail = 'owner-endpoints@example.com'
  const memberEmail = 'member-endpoints@example.com'
  const target = 'https://deliveries.example.invalid/webhook'
  let targetRequests = 0
  async function verifyNoDelivery(page: Page) {
    await page.route('https://deliveries.example.invalid/**', route => {
      targetRequests++
      return route.abort()
    })
  }
  try {
    const [a, b] = await Promise.all([account(request, ownerEmail, password), account(request, memberEmail, password)])
    const org = await request.post(apiOrigin + '/v1/organisations', { headers: a, data: { name: '端点测试组织' } })
    expect(org.status()).toBe(201)
    const orgID = (await org.json()).id
    const organisation = '/organisations/' + orgID
    const projects = organisation + '/projects'
    const invite = await request.post(apiOrigin + '/v1' + organisation + '/invites', { headers: a, data: { email: memberEmail } })
    expect(invite.status()).toBe(201)
    expect((await request.post(apiOrigin + '/v1/me/organisation-invites/' + (await invite.json()).id + '/accept', { headers: b })).status()).toBe(204)
    const detailPaths: string[] = []
    for (const name of ['入账项目', '审计项目']) {
      const response = await request.post(apiOrigin + '/v1' + projects, { headers: a, data: { name } })
      expect(response.status()).toBe(201)
      detailPaths.push(projects + '/' + (await response.json()).id)
    }
    const first = detailPaths[0]
    const second = detailPaths[1]
    const collection = '/v1' + first + '/endpoints'
    const panel = (page: Page) => page.getByRole('region', { name: '端点', exact: true })
    await Promise.all([verifyNoDelivery(owner), verifyNoDelivery(member)])
    await Promise.all([login(owner, ownerEmail, password), login(member, memberEmail, password)])
    await Promise.all([owner, member].map(page => expect(page.getByRole('heading', { name: '我的组织' })).toBeVisible()))

    await owner.route('**' + collection + '?*', route => route.abort('internetdisconnected'), { times: 1 })
    await owner.goto(webOrigin + first)
    const area = panel(owner)
    await area.getByRole('button', { name: '重新加载端点' }).click()
    await expect(area.getByText('暂无端点', { exact: true })).toBeVisible()
    await area.getByRole('button', { name: '创建端点' }).click()
    const form = owner.getByRole('dialog', { name: /^(创建|编辑)端点$/ })
    const name = form.getByLabel('端点名称')
    const url = form.getByLabel('目标 URL')
    const description = form.getByLabel('描述')
    const submit = form.getByRole('button', { name: '保存端点' })
    await expect(name).toBeFocused()
    await name.fill('订单回调')
    await url.fill('https://user@deliveries.example.invalid/webhook')
    await expect(submit).toBeDisabled()
    await url.fill(target)
    await description.fill('初始说明')
    const added = owner.waitForResponse(r => new URL(r.url()).pathname === collection && r.request().method() === 'POST')
    await submit.click()
    const created = await added
    expect(created.status()).toBe(201)
    expect(created.request().postDataJSON()).toEqual({ name: '订单回调', target_url: target, description: '初始说明' })
    const stored = await request.get(apiOrigin + collection, { headers: a })
    expect(stored.status()).toBe(200)
    const persisted = await stored.json()
    expect(persisted).toHaveLength(1)
    expect(persisted[0]).toMatchObject({ name: '订单回调', target_url: target, description: '初始说明', status: 'active' })
    const item = collection + '/' + persisted[0].id
    const existing = await request.post(apiOrigin + collection, { headers: a, data: { name: '保留名称', target_url: target } })
    expect(existing.status()).toBe(201)

    await area.getByRole('button', { name: '创建端点' }).click()
    await name.fill('订单回调')
    await url.fill(target)
    await description.fill('要保留的描述')
    await submit.click()
    await expect(owner.getByRole('alert')).toHaveText('本项目已存在同名端点')
    await expect(name).toHaveValue('订单回调')
    await expect(description).toHaveValue('要保留的描述')
    await form.getByRole('button', { name: '取消', exact: true }).click()
    await expect(form).toBeHidden()
    const toggle = owner.getByRole('switch', { name: '订单回调 启用状态' })
    await expect(toggle).toBeChecked()
    await toggle.click()
    const dialog = owner.getByRole('dialog', { name: '停用端点' })
    await dialog.getByRole('button', { name: '确认停用' }).click()
    await expect(toggle).not.toBeChecked()
    await expect(area.getByRole('list', { name: '端点列表' })).toBeVisible()
    await toggle.press('Space')
    await expect(toggle).toBeChecked()
    const loadDetail = owner.waitForResponse(r => new URL(r.url()).pathname === item && r.request().method() === 'GET')
    await area.getByRole('button', { name: '订单回调', exact: true }).click()
    expect((await loadDetail).status()).toBe(200)
    await expect(area.getByText('初始说明')).toBeVisible()
    await area.getByRole('button', { name: '编辑端点' }).click()
    const save = form.getByRole('button', { name: '保存修改' })
    await expect(save).toBeDisabled()
    await name.fill('保留名称')
    const collision = owner.waitForResponse(r => new URL(r.url()).pathname === item && r.request().method() === 'PATCH')
    await save.click()
    expect((await collision).status()).toBe(409)
    await expect(name).toHaveValue('保留名称')
    await expect(description).toHaveValue('初始说明')
    await name.fill('订单回调')
    await description.fill('')
    async function verifyPatch(control: typeof toggle, expected: object) {
      const response = owner.waitForResponse(r => new URL(r.url()).pathname === item && r.request().method() === 'PATCH')
      await control.click()
      const result = await response
      expect(result.status()).toBe(200)
      expect(result.request().postDataJSON()).toEqual(expected)
    }
    await verifyPatch(save, { description: '' })
    await expect(area.getByText('—', { exact: true })).toBeVisible()
    await area.getByRole('button', { name: '编辑端点' }).click()
    await url.fill(target + '?v=2')
    await verifyPatch(save, { target_url: target + '?v=2' })
    await expect(area.getByText(target + '?v=2', { exact: true })).toBeVisible()
    await toggle.click()
    await expect(dialog).toContainText('停用后可以重新启用')
    await expect(dialog.getByRole('button', { name: '取消' })).toBeFocused()
    await owner.keyboard.press('Escape')
    await expect(area.getByText('已启用', { exact: true })).toBeVisible()
    await toggle.click()
    await verifyPatch(dialog.getByRole('button', { name: '确认停用' }), { status: 'disabled' })
    await expect(area.getByText('已停用', { exact: true })).toBeVisible()
    await verifyPatch(toggle, { status: 'active' })
    await expect(area.getByText('已启用', { exact: true })).toBeVisible()

    await member.goto(webOrigin + first)
    const readOnly = panel(member)
    await expect(readOnly.getByRole('switch')).toHaveCount(0)
    await expect(readOnly.getByRole('button', { name: '创建端点' })).toHaveCount(0)
    const memberRead = member.waitForResponse(r => new URL(r.url()).pathname === item && r.request().method() === 'GET')
    await readOnly.getByRole('button', { name: '订单回调', exact: true }).click()
    expect((await memberRead).status()).toBe(200)
    await expect(readOnly.getByText(target + '?v=2', { exact: true })).toBeVisible()
    await expect(readOnly.getByRole('switch')).toHaveCount(0)
    await expect(readOnly.getByRole('button', { name: /编辑端点|停用端点|启用端点/ })).toHaveCount(0)
    expect((await request.patch(apiOrigin + item, { headers: b, data: { status: 'disabled' } })).status()).toBe(403)

    for (let i = 1; i <= 21; i++) {
      const seeded = await request.post(apiOrigin + '/v1' + second + '/endpoints', { headers: a, data: { name: '审计-' + i, target_url: target } })
      expect(seeded.status()).toBe(201)
    }
    // 延迟同一组织的第一个项目的真实列表响应，在第二个项目就绪后再放行。
    let started!: () => void
    let release!: () => void
    let finished!: () => void
    const captured = new Promise<void>(resolve => { started = resolve })
    const gate = new Promise<void>(resolve => { release = resolve })
    const delivered = new Promise<void>(resolve => { finished = resolve })
    await owner.route('**' + collection + '?*', async route => {
      const response = await route.fetch()
      started()
      await gate
      try { await route.fulfill({ response }) } finally { finished() }
    }, { times: 1 })
    await area.getByRole('button', { name: '返回端点列表' }).click()
    await captured
    try {
      await owner.getByRole('link', { name: '返回项目列表' }).click()
      await owner.getByRole('link', { name: '审计项目' }).click()
      await expect(area.getByRole('listitem')).toHaveCount(20)
    } finally { release() }
    await delivered
    await expect(area.getByRole('button', { name: '订单回调' })).toHaveCount(0)
    await area.getByRole('button', { name: '下一页' }).click()
    await expect(area.getByRole('listitem')).toHaveCount(1)
    await area.getByRole('button', { name: '上一页' }).click()
    await expect(area.getByRole('listitem')).toHaveCount(20)
    await owner.setViewportSize({ width: 375, height: 812 })
    expect(await owner.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true)
    expect(targetRequests).toBe(0)
  } finally {
    await Promise.all([owner.close(), member.close()])
  }
})

test('端点订阅支持多标签、全部事件、独立启停与成员只读', async ({ browser, request }) => {
  const owner = await browser.newPage()
  const member = await browser.newPage()
  const password = randomBytes(18).toString('hex')
  const ownerEmail = 'owner-subscriptions@example.com'
  const memberEmail = 'member-subscriptions@example.com'
  try {
    const [headers, memberHeaders] = await Promise.all([
      account(request, ownerEmail, password), account(request, memberEmail, password),
    ])
    const orgs = apiOrigin + '/v1/organisations'
    const org = await request.post(orgs, { headers, data: { name: '订阅小组' } })
    expect(org.status()).toBe(201)
    const organisation = '/organisations/' + (await org.json()).id
    const invite = await request.post(apiOrigin + '/v1' + organisation + '/invites', { headers, data: { email: memberEmail } })
    expect(invite.status()).toBe(201)
    const accept = apiOrigin + '/v1/me/organisation-invites/' + (await invite.json()).id + '/accept'
    expect((await request.post(accept, { headers: memberHeaders })).status()).toBe(204)
    const project = await request.post(apiOrigin + '/v1' + organisation + '/projects', { headers, data: { name: '订单' } })
    expect(project.status()).toBe(201)
    const detail = organisation + '/projects/' + (await project.json()).id
    const collection = '/v1' + detail + '/endpoints'
    const createEndpoint = async (name: string) => {
      const result = await request.post(apiOrigin + collection, { headers, data: { name, target_url: 'https://orders.example.invalid/events' } })
      expect(result.status()).toBe(201)
      return collection + '/' + (await result.json()).id + '/subscription'
    }
    const path = await createEndpoint('订单通知')
    const second = await createEndpoint('库存通知')
    await Promise.all([login(owner, ownerEmail, password), login(member, memberEmail, password)])
    await Promise.all([owner, member].map(async page => {
      await expect(page.getByRole('heading', { name: '我的组织' })).toBeVisible()
      await page.goto(webOrigin + detail)
      await page.getByRole('button', { name: '订单通知', exact: true }).click()
      await expect(page.getByText('尚未配置订阅')).toBeVisible()
    }))
    const panel = owner.getByRole('region', { name: '事件订阅' })
    const readOnly = member.getByRole('region', { name: '事件订阅' })
    await expect(readOnly.getByRole('button')).toHaveCount(0)
    await panel.getByRole('button', { name: '创建订阅' }).click()
    const form = owner.getByRole('dialog', { name: /^(创建|编辑)订阅$/ })
    const field = form.getByLabel('事件类型', { exact: true })
    const save = form.getByRole('button', { name: '保存订阅' })
    await expect(save).toBeDisabled()
    await field.fill(' order.created ')
    await field.press('Enter')
    await expect(form.getByRole('button', { name: '移除 order.created' })).toBeVisible()
    await field.fill('order.created')
    await expect(save).toBeDisabled()
    await field.fill('order.*')
    await expect(save).toBeDisabled()
    await field.fill('order.paid')
    await field.press('Enter')
    const created = owner.waitForResponse(res => res.url().endsWith(path) && res.request().method() === 'POST')
    await save.click()
    const response = await created
    expect(response.status()).toBe(201)
    expect(response.request().postDataJSON()).toEqual({ event_types: ['order.created', 'order.paid'] })
    await expect(form).toBeHidden()
    await expect(panel.locator('time')).toHaveCount(2)
    const toggle = panel.getByRole('switch', { name: '订阅启用状态' })
    const endpoint = owner.getByRole('switch', { name: '订单通知 启用状态' })
    await expect(toggle).toBeChecked()
    await panel.getByRole('button', { name: '编辑订阅' }).click()
    await form.getByRole('button', { name: '移除 order.created' }).click()
    await field.fill('Order.Paid')
    await form.getByRole('button', { name: '添加' }).click()
    await save.click()
    await expect(form).toBeHidden()
    await expect(panel.getByText('order.created', { exact: true })).toHaveCount(0)
    await expect(panel.getByText('Order.Paid', { exact: true })).toBeVisible()
    await toggle.click()
    await expect(toggle).not.toBeChecked()
    await expect(endpoint).toBeChecked()
    await panel.getByRole('button', { name: '编辑订阅' }).click()
    await form.getByLabel('订阅全部事件').check()
    const patched = owner.waitForResponse(res => res.url().endsWith(path) && res.request().method() === 'PATCH')
    await save.click()
    expect((await patched).request().postDataJSON()).toEqual({ event_types: ['*'] })
    await expect(form).toBeHidden()
    await expect(panel.getByText('全部事件', { exact: true })).toBeVisible()
    await expect(toggle).not.toBeChecked()
    await toggle.click()
    await expect(toggle).toBeChecked()
    await endpoint.click()
    await owner.getByRole('button', { name: '确认停用' }).click()
    await expect(panel.getByText(/端点已停用/)).toBeVisible()
    await expect(toggle).toBeChecked()
    await member.reload()
    await member.getByRole('button', { name: '订单通知', exact: true }).click()
    await expect(readOnly.getByText('全部事件', { exact: true })).toBeVisible()
    await expect(readOnly.getByText('已启用', { exact: true })).toBeVisible()
    await expect(readOnly.getByRole('switch')).toHaveCount(0)
    await expect(readOnly.getByRole('button')).toHaveCount(0)
    await endpoint.click()
    await expect(endpoint).toBeChecked()
    await expect(panel.getByText(/端点已停用/)).toHaveCount(0)

    // 在另一会话抢先创建订阅，原页面应读回实际配置。
    await owner.getByRole('button', { name: '返回端点列表' }).click()
    await owner.getByRole('button', { name: '库存通知', exact: true }).click()
    await panel.getByRole('button', { name: '创建订阅' }).click()
    await field.fill('stock.in')
    expect((await request.post(apiOrigin + second, { headers, data: { event_types: ['stock.out'] } })).status()).toBe(201)
    await save.click()
    await expect(panel.getByText('stock.out', { exact: true })).toBeVisible()
    await expect(panel.getByText('全部事件', { exact: true })).toHaveCount(0)
    await owner.setViewportSize({ width: 375, height: 812 })
    await panel.getByRole('button', { name: '编辑订阅' }).click()
    await expect(form.getByRole('button', { name: '移除 stock.out' })).toBeVisible()
    expect(await form.evaluate(element => element.scrollWidth <= element.clientWidth)).toBe(true)
  } finally {
    await Promise.all([owner.close(), member.close()])
  }
})
