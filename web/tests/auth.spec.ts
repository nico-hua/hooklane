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
  ...process.env, API_PORT: '0', POSTGRES_PORT: '0', REDIS_PORT: '0', REDIS_PASSWORD: '', REDIS_DB: '0',
  POSTGRES_USER: 'verify', POSTGRES_DB: 'verify', POSTGRES_PASSWORD: randomBytes(24).toString('hex'),
  JWT_SIGNING_KEY: key.toString('base64'),
  ENDPOINT_ENCRYPTION_KEY: randomBytes(32).toString('base64'),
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
  compose('up', '-d', '--build', '--wait', '--wait-timeout', '120', 'server', 'postgres', 'redis')
  apiOrigin = 'http://' + compose('port', 'server', '8080')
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
  compose('stop', 'server')
  await retry().click()
  await expect(retry()).toBeVisible()
  expect(await hasToken()).toBe(true)
  compose('up', '-d', '--wait', '--wait-timeout', '90', 'postgres', 'server')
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
  expect(leaked || jwtText.test(compose('logs', '--no-color', 'server'))).toBe(false)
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
    await expect(alice.getByRole('heading', { level: 1, name: '支付生产', exact: true })).toBeVisible()
    await expect(alice.getByRole('link', { name: '返回组织列表' })).toHaveText('我的组织')
    await expect(alice.getByRole('link', { name: '返回项目列表' })).toHaveText('支付小组')
    await alice.getByRole('button', { name: '改名', exact: true }).click()
    await expect(newName).toHaveValue('支付生产')
    await renameDialog.getByRole('button', { name: '取消' }).click()
    await expect(renameDialog).toBeHidden()
    await alice.getByRole('button', { name: '项目信息' }).click()
    const metadata = alice.getByRole('dialog', { name: '项目信息' })
    await expect(metadata.getByText(new URL(detail).pathname.split('/').pop()!, { exact: true })).toBeVisible()
    await expect(metadata).toContainText(orgA)
    await expect(metadata.locator('time')).toHaveCount(2)
    await alice.keyboard.press('Escape')
    await expect(metadata).toBeHidden()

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

    // 固定每页 50 条的项目列表也能直接跳到只有一个项目的末页。
    for (let i = 1; i <= 49; i++) {
      const created = await request.post(`${orgs}/${orgA}/projects`, { headers: a, data: { name: '批次-' + i } })
      expect(created.status()).toBe(201)
    }
    await alice.getByRole('link', { name: '返回项目列表' }).click()
    const pages = alice.getByRole('navigation', { name: '项目分页' })
    await expect(pages).toContainText('共 2 页')
    await pages.getByLabel('跳转页码').fill('2')
    await pages.getByRole('button', { name: '跳转' }).click()
    await expect(pages).toContainText('第 2 页')
    await expect(pages.getByRole('button', { name: '下一页' })).toBeDisabled()
    await expect(alice.getByRole('list', { name: '项目', exact: true }).getByRole('listitem')).toHaveCount(1)
    await expect(alice.getByRole('link', { name: '支付生产', exact: true })).toBeVisible()
  } finally {
    await Promise.all([alice.close(), bob.close()])
  }
})

async function expectProjectFits(page: Page) {
  const overflow = await page.evaluate(() => ({
    width: document.documentElement.scrollWidth - window.innerWidth,
    height: document.documentElement.scrollHeight - window.innerHeight,
  }))
  expect(overflow.width).toBeLessThanOrEqual(0)
  expect(overflow.height).toBeLessThanOrEqual(0)
  // 页面固定高度时仍要防止表格或主内容靠内部滚动才能看到整页记录。
  const containers = page.locator('.project-main, .data-viewport')
  expect(await containers.evaluateAll(elements => elements.every(element =>
    element.scrollHeight <= element.clientHeight && element.scrollWidth <= element.clientWidth,
  ))).toBe(true)
}

// 以界面显示的容量分段核对完整数据，另用不同高度验证容量确实随可用空间变化。
function projectList(page: Page, kind: '端点' | '事件' | '投递') {
  const rows = page.getByRole('list', { name: kind + '列表' }).getByRole('listitem')
  const nav = page.getByRole('navigation', { name: kind + '分页' })
  const next = nav.getByRole('button', { name: '下一页' })
  const previous = nav.getByRole('button', { name: '上一页' })
  const input = nav.getByLabel('跳转页码')
  const jump = nav.getByRole('button', { name: '跳转', exact: true })

  async function goTo(number: number) {
    await input.fill(String(number))
    await jump.click()
  }

  async function pageSize() {
    await expect(rows.first()).toBeVisible()
    const size = (await nav.innerText()).match(/每页\s*(\d+)\s*条/)
    expect(size).toBeTruthy()
    return Number(size![1])
  }

  async function checkPage(expected: string[], number: number, size: number) {
    const names = expected.slice((number - 1) * size, number * size)
    await expect(nav).toContainText('第 ' + number + ' 页')
    await expect(nav).toContainText('共 ' + Math.ceil(expected.length / size) + ' 页')
    await expect(rows).toHaveCount(names.length)
    for (const [i, name] of names.entries()) {
      await expect(rows.nth(i).getByRole('button', { name, exact: true })).toBeVisible()
    }
    await expect(previous).toBeEnabled({ enabled: number > 1 })
    await expect(next).toBeEnabled({ enabled: number * size < expected.length })
    await expect(nav).toBeInViewport({ ratio: 1 })
    await expect(input).toBeInViewport({ ratio: 1 })
    await expect(jump).toBeInViewport({ ratio: 1 })
    await expect(rows.last()).toBeInViewport({ ratio: 1 })
    await expectProjectFits(page)
  }

  async function checkAllPages(expected: string[]) {
    const size = await pageSize()
    expect(size).toBeGreaterThan(0)
    expect(size).toBeLessThan(expected.length)
    const last = Math.ceil(expected.length / size)
    for (let number = 1; number <= last; number++) {
      if (number > 1) await next.click()
      await checkPage(expected, number, size)
    }
    return { last, size }
  }

  return { rows, nav, input, next, previous, goTo, pageSize, checkPage, checkAllPages }
}

test('端点创建与编辑、停用恢复、成员只读及项目切换', async ({ browser, request }, info) => {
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
    const panel = (page: Page) => page.getByRole('region', { name: '端点管理', exact: true })
    const detail = owner.getByRole('dialog', { name: '端点详情' })
    await Promise.all([verifyNoDelivery(owner), verifyNoDelivery(member)])
    await Promise.all([login(owner, ownerEmail, password), login(member, memberEmail, password)])
    await Promise.all([owner, member].map(page => expect(page.getByRole('heading', { name: '我的组织' })).toBeVisible()))

    await owner.setViewportSize({ width: 1920, height: 1080 })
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
    const concurrency = form.getByRole('spinbutton', { name: '最大并发数' })
    await expect(concurrency).toHaveValue('2')
    for (const value of ['', '0', '-1', '1.5', '2147483648']) {
      await concurrency.fill(value)
      await expect(concurrency).toHaveAttribute('aria-invalid', 'true')
      await expect(submit).toBeDisabled()
    }
    await concurrency.fill('3')
    await expect(concurrency).toHaveAttribute('aria-invalid', 'false')
    await expect(submit).toBeEnabled()
    const enableRate = form.getByRole('switch', { name: '启用限流' })
    const rate = form.getByRole('spinbutton', { name: /每秒请求数/ })
    const burst = form.getByRole('spinbutton', { name: '突发容量' })
    const enableBreaker = form.getByRole('switch', { name: '启用熔断' })
    await expect(enableBreaker).not.toBeChecked()
    await enableBreaker.click()
    await expect(enableRate).not.toBeChecked()
    await expect(rate).toHaveCount(0)
    await enableRate.click()
    await expect(rate).toHaveValue('20')
    await expect(burst).toHaveValue('40')
    for (const value of ['', '0', '2.5', '10001']) {
      await rate.fill(value)
      await expect(submit).toBeDisabled()
    }
    await rate.fill('20')
    await burst.fill('-1')
    await expect(submit).toBeDisabled()
    await burst.fill('40')
    await expect(form).toContainText('长期平均每秒允许 20 次请求')
    await expect(rate).toHaveAttribute('aria-invalid', 'false')
    await expect(burst).toHaveAttribute('aria-invalid', 'false')
    await form.screenshot({ path: info.outputPath('endpoint-limits.png'), animations: 'disabled' })
    const added = owner.waitForResponse(r => new URL(r.url()).pathname === collection && r.request().method() === 'POST')
    await submit.click()
    const created = await added
    expect(created.status()).toBe(201)
    expect(created.request().postDataJSON()).toEqual({
      name: '订单回调', target_url: target, description: '初始说明', max_concurrency: 3,
      rate_limit: 20, rate_limit_burst: 40, circuit_breaker_enabled: true,
    })
    expect(created.headers()['cache-control']).toContain('no-store')
    const issued = owner.getByRole('dialog', { name: '端点创建成功' })
    await expect(issued.getByText('请妥善保存此密钥，关闭窗口后将无法再次查看。')).toBeVisible()
    // 仅在页面内验证复制结果，不把密钥写进真实剪贴板或测试输出。
    await owner.evaluate(() => {
      let copied = false
      Object.defineProperty(navigator, 'clipboard', { value: {
        async writeText(value: string) {
          copied = /^whsec_[A-Za-z0-9_-]{43}$/.test(value) &&
            value === document.querySelector('[aria-label="Signing Secret"]')?.textContent
        },
        async readText() { return copied ? 'ok' : 'invalid' },
      } })
    })
    await issued.getByRole('button', { name: '复制密钥' }).click()
    expect(await owner.evaluate(() => navigator.clipboard.readText())).toBe('ok')
    expect(await owner.evaluate(() => [localStorage, sessionStorage].some(s => JSON.stringify(s).includes('whsec_')))).toBe(false)
    await issued.getByRole('button', { name: '我已保存' }).click()
    await expect(owner.getByLabel('Signing Secret')).toHaveCount(0)
    const stored = await request.get(apiOrigin + collection, { headers: a })
    expect(stored.status()).toBe(200)
    const persisted = await stored.json()
    expect(persisted).toHaveLength(1)
    expect(persisted[0]).toMatchObject({ name: '订单回调', target_url: target, description: '初始说明', status: 'active' })
    expect(persisted[0].signing_enabled).toBe(true)
    expect(persisted[0]).toMatchObject({ max_concurrency: 3, rate_limit: 20, rate_limit_burst: 40, circuit_breaker_enabled: true })
    expect('secret' in persisted[0] || 'secret_ciphertext' in persisted[0]).toBe(false)
    const item = collection + '/' + persisted[0].id
    const existing = await request.post(apiOrigin + collection, { headers: a, data: { name: '保留名称', target_url: target } })
    expect(existing.status()).toBe(201)
    expect((await existing.json()).max_concurrency).toBe(2)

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
    const rowToggle = area.getByRole('switch', { name: '订单回调 启用状态' })
    await expect(rowToggle).toBeChecked()
    await rowToggle.click()
    const dialog = owner.getByRole('dialog', { name: '停用端点' })
    await dialog.getByRole('button', { name: '确认停用' }).click()
    await expect(rowToggle).not.toBeChecked()
    await expect(area.getByRole('list', { name: '端点列表' })).toBeVisible()
    await rowToggle.press('Space')
    await expect(rowToggle).toBeChecked()
    const loadDetail = owner.waitForResponse(r => new URL(r.url()).pathname === item && r.request().method() === 'GET')
    await area.getByRole('button', { name: '订单回调', exact: true }).click()
    expect((await loadDetail).status()).toBe(200)
    await expect(detail.getByRole('tab', { name: '基本信息', selected: true })).toBeVisible()
    await expect(detail.getByText('初始说明')).toBeVisible()
    const protection = detail.getByRole('region', { name: '熔断保护' })
    const refreshBreaker = protection.getByRole('button', { name: '刷新熔断状态' })
    await expect(protection.getByText('正常', { exact: true })).toBeVisible()
    await expect(protection.getByText('0.00%')).toBeVisible()
    // 仅在本次验收的独立 Redis 中准备统计数据，检验 API 和抽屉对时间窗口的展示。
    const redis = (...args: string[]) => compose('exec', '-T', 'redis', 'redis-cli', '--raw', ...args)
    const prefix = 'hooklane:breaker:{' + persisted[0].id + '}:'
    const [seconds] = redis('TIME').split(/\s+/)
    redis('HSET', prefix + 'state', 'state', 'open', 'version', 'test', 'open_until', String(Number(seconds) * 1000 + 120000))
    redis('HSET', prefix + 'window', 'width', '60', 's' + seconds, '10', 'f' + seconds, '20')
    await refreshBreaker.click()
    await expect(protection.getByText('熔断中')).toBeVisible()
    await expect(protection.getByText('30 次')).toBeVisible()
    await expect(protection.getByText('66.67%')).toBeVisible()
    await expect(protection.getByText(/冷却结束时间/)).toBeVisible()
    await protection.screenshot({ path: info.outputPath('breaker-status.png'), animations: 'disabled' })
    redis('HSET', prefix + 'state', 'open_until', '1')
    await refreshBreaker.click()
    await expect(protection.getByText('半开探测')).toBeVisible()
    redis('DEL', prefix + 'state', prefix + 'window')
    compose('stop', 'redis')
    try {
      const unavailable = owner.waitForResponse(r => new URL(r.url()).pathname === item + '/circuit-breaker')
      await refreshBreaker.click()
      expect((await unavailable).status()).toBe(503)
      await expect(protection.getByText('熔断状态暂不可用')).toBeVisible()
      expect((await request.get(apiOrigin + item, { headers: b })).status()).toBe(200)
    } finally {
      compose('start', '--wait', 'redis')
    }
    await refreshBreaker.click()
    await expect(protection.getByText('正常', { exact: true })).toBeVisible()
    for (const label of ['HMAC-SHA256', 'X-Hooklane-Signature', 'X-Hooklane-Timestamp']) {
      await expect(detail.getByText(label, { exact: true })).toBeVisible()
    }
    await expect(detail.getByRole('button', { name: '生成签名密钥' })).toHaveCount(0)
    await expect(detail.getByLabel('Signing Secret')).toHaveCount(0)
    await detail.getByRole('button', { name: '编辑端点' }).click()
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
    const toggle = detail.getByRole('switch', { name: '订单回调 启用状态' })
    async function verifyPatch(control: typeof toggle, expected: object) {
      const response = owner.waitForResponse(r => new URL(r.url()).pathname === item && r.request().method() === 'PATCH')
      await control.click()
      const result = await response
      expect(result.status()).toBe(200)
      expect(result.request().postDataJSON()).toEqual(expected)
    }
    await verifyPatch(save, { description: '' })
    await expect(detail.getByText('—', { exact: true })).toBeVisible()
    await expect(detail.getByText('20 QPS')).toBeVisible()
    await expect(detail.getByText('3 个请求', { exact: true })).toBeVisible()
    await detail.getByRole('button', { name: '编辑端点' }).click()
    await expect(concurrency).toHaveValue('3')
    await concurrency.fill('4')
    await verifyPatch(save, { max_concurrency: 4 })
    await expect(detail.getByText('4 个请求', { exact: true })).toBeVisible()
    await detail.getByRole('button', { name: '编辑端点' }).click()
    await expect(enableBreaker).toBeChecked()
    await enableBreaker.click()
    await verifyPatch(save, { circuit_breaker_enabled: false })
    await expect(protection.getByText('未启用熔断')).toBeVisible()
    await detail.getByRole('button', { name: '编辑端点' }).click()
    await enableBreaker.click()
    await verifyPatch(save, { circuit_breaker_enabled: true })
    await expect(protection.getByText('正常', { exact: true })).toBeVisible()
    await detail.getByRole('button', { name: '编辑端点' }).click()
    await expect(enableRate).toBeChecked()
    await rate.fill('9')
    await verifyPatch(save, { rate_limit: 9 })
    await expect(detail.getByText('9 QPS')).toBeVisible()
    await expect(detail.getByText('40 次', { exact: true })).toBeVisible()
    await detail.getByRole('button', { name: '编辑端点' }).click()
    await enableRate.click()
    await verifyPatch(save, { rate_limit: 0, rate_limit_burst: 0 })
    await expect(detail.getByText('未启用限流')).toBeVisible()
    await detail.getByRole('button', { name: '编辑端点' }).click()
    await enableRate.click()
    await rate.fill('5')
    await burst.fill('10')
    await verifyPatch(save, { rate_limit: 5, rate_limit_burst: 10 })
    await expect(detail.getByText('5 QPS')).toBeVisible()
    await detail.getByRole('button', { name: '编辑端点' }).click()
    await url.fill(target + '?v=2')
    await verifyPatch(save, { target_url: target + '?v=2' })
    await expect(detail.getByText(target + '?v=2', { exact: true })).toBeVisible()
    await toggle.click()
    await expect(dialog).toContainText('停用后可以重新启用')
    await expect(dialog.getByRole('button', { name: '取消' })).toBeFocused()
    await owner.keyboard.press('Escape')
    await expect(toggle).toBeVisible()
    await expect(toggle).toHaveText('已启用')
    await expect(toggle).toBeChecked()
    await toggle.click()
    await verifyPatch(dialog.getByRole('button', { name: '确认停用' }), { status: 'disabled' })
    await expect(detail.getByText('已停用', { exact: true })).toBeVisible()
    await verifyPatch(toggle, { status: 'active' })
    await expect(toggle).toBeVisible()
    await expect(toggle).toHaveText('已启用')
    await expect(toggle).toBeChecked()
    await detail.getByRole('button', { name: '关闭', exact: true }).click()
    await expect(rowToggle).toBeChecked()
    await expect(area.getByText(target + '?v=2', { exact: true })).toBeVisible()

    await member.goto(webOrigin + first)
    const readOnly = panel(member)
    await expect(readOnly.getByRole('list', { name: '端点列表' })).toBeVisible()
    await expect(readOnly.getByRole('switch')).toHaveCount(0)
    await expect(readOnly.getByRole('button', { name: '创建端点' })).toHaveCount(0)
    const memberRead = member.waitForResponse(r => new URL(r.url()).pathname === item && r.request().method() === 'GET')
    await readOnly.getByRole('listitem').filter({ hasText: '订单回调' }).getByRole('button', { name: '详情' }).click()
    expect((await memberRead).status()).toBe(200)
    const memberDetail = member.getByRole('dialog', { name: '端点详情' })
    await expect(memberDetail.getByText(target + '?v=2', { exact: true })).toBeVisible()
    await expect(memberDetail.getByText('已启用限流')).toBeVisible()
    await expect(memberDetail.getByText('最大并发数')).toBeVisible()
    await expect(memberDetail.getByText('4 个请求', { exact: true })).toBeVisible()
    await expect(memberDetail.getByRole('spinbutton', { name: '最大并发数' })).toHaveCount(0)
    expect((await request.patch(apiOrigin + item, { headers: b, data: { max_concurrency: 1 } })).status()).toBe(403)
    await expect(memberDetail.getByText('已启用熔断')).toBeVisible()
    await expect(memberDetail.getByText('正常', { exact: true })).toBeVisible()
    expect((await request.patch(apiOrigin + item, { headers: b, data: { circuit_breaker_enabled: false } })).status()).toBe(403)
    await expect(memberDetail.getByText('5 QPS')).toBeVisible()
    await expect(memberDetail.getByText('10 次', { exact: true })).toBeVisible()
    expect((await request.patch(apiOrigin + item, { headers: b, data: { rate_limit: 2 } })).status()).toBe(403)
    await expect(memberDetail.getByRole('switch')).toHaveCount(0)
    await expect(memberDetail.getByRole('button', { name: /编辑端点|停用端点|启用端点/ })).toHaveCount(0)
    expect((await request.patch(apiOrigin + item, { headers: b, data: { status: 'disabled' } })).status()).toBe(403)

    await expect(memberDetail.getByText('HMAC-SHA256')).toBeVisible()
    await expect(memberDetail.getByRole('button', { name: '生成签名密钥' })).toHaveCount(0)
    await expect(memberDetail.getByLabel('Signing Secret')).toHaveCount(0)
    // 在本次临时 Compose 数据库中直接建立没有密钥的历史端点。
    const firstID = first.split('/').at(-1)!
    if (!/^[a-f0-9-]{36}$/.test(firstID)) throw new Error('无效的测试项目 ID')
    compose('exec', '-T', 'postgres', 'psql', '-U', 'verify', '-d', 'verify', '-v', 'ON_ERROR_STOP=1', '-c',
      `INSERT INTO endpoints(project_id,name,target_url) VALUES('${firstID}','历史端点','https://example.invalid/old')`)
    await Promise.all([owner.reload(), member.reload()])
    for (const page of [owner, member]) {
      await panel(page).getByRole('button', { name: '历史端点', exact: true }).click()
      await expect(page.getByRole('dialog', { name: '端点详情' })).toContainText('未启用')
    }
    await expect(memberDetail.getByRole('button', { name: '生成签名密钥' })).toHaveCount(0)
    const initialized = owner.waitForResponse(r => r.request().method() === 'POST' && r.url().endsWith('/secret'))
    await detail.getByRole('button', { name: '生成签名密钥' }).click()
    expect((await initialized).status()).toBe(201)
    const initializedDialog = owner.getByRole('dialog', { name: '签名密钥已生成' })
    await expect(initializedDialog.getByLabel('Signing Secret')).toBeVisible()
    await owner.keyboard.press('Escape')
    await expect(owner.getByLabel('Signing Secret')).toHaveCount(0)
    await expect(detail.getByText('HMAC-SHA256')).toBeVisible()
    await expect(detail.getByRole('button', { name: '生成签名密钥' })).toHaveCount(0)
    await detail.getByRole('button', { name: '关闭', exact: true }).click()

    const expected = Array.from({ length: 21 }, (_, i) => '审计-' + (i + 1))
    for (const name of expected) {
      const seeded = await request.post(apiOrigin + '/v1' + second + '/endpoints', { headers: a, data: { name, target_url: target } })
      expect(seeded.status()).toBe(201)
    }
    expected.reverse()
    const list = projectList(owner, '端点')
    // 改变可用高度触发重载，延迟第一个项目的真实响应，在第二个项目就绪后再放行。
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
    await owner.setViewportSize({ width: 1366, height: 768 })
    await captured
    try {
      await owner.getByRole('link', { name: '返回项目列表' }).click()
      await owner.getByRole('link', { name: '审计项目' }).click()
      await list.checkPage(expected, 1, await list.pageSize())
    } finally { release() }
    await delivered
    await expect(area.getByRole('button', { name: '订单回调' })).toHaveCount(0)
    const { last, size } = await list.checkAllPages(expected)
    for (let number = last - 1; number >= 1; number--) {
      await list.previous.click()
      await list.checkPage(expected, number, size)
    }
    await list.goTo(last)
    await list.checkPage(expected, last, size)
    await list.goTo(1)
    await list.checkPage(expected, 1, size)
    await owner.setViewportSize({ width: 1920, height: 1080 })
    await expect.poll(list.pageSize).toBeGreaterThan(size)
    const largeSize = await list.pageSize()
    await list.checkPage(expected, 1, largeSize)
    await owner.setViewportSize({ width: 375, height: 812 })
    await expect.poll(list.pageSize).toBeLessThan(largeSize)
    await list.checkAllPages(expected)

    // 模拟服务端已经提交但浏览器没有收到一次性响应。客户端只应读取列表。
    const secondCollection = '/v1' + second + '/endpoints'
    let writes = 0
    owner.on('request', req => {
      if (req.method() === 'POST' && new URL(req.url()).pathname === secondCollection) writes++
    })
    await owner.route('**' + secondCollection, async route => {
      const result = await route.fetch()
      expect(result.status()).toBe(201)
      await route.abort('connectionclosed')
    }, { times: 1 })
    await area.getByRole('button', { name: '创建端点' }).click()
    await name.fill('响应丢失')
    await url.fill(target)
    await submit.click()
    await expect(form.getByRole('alert')).toContainText('未能确认创建结果')
    await form.getByRole('button', { name: '取消', exact: true }).click()
    await expect(area.getByRole('button', { name: '响应丢失', exact: true })).toBeVisible()
    expect(writes).toBe(1)
    await expect(issued).toHaveCount(0)

    // 在弹窗打开时离开项目，浏览器前进回到原页面也不能还原明文。
    await area.getByRole('button', { name: '创建端点' }).click()
    await name.fill('离开项目')
    await url.fill(target)
    await submit.click()
    await expect(issued.getByLabel('Signing Secret')).toBeVisible()
    await owner.goBack()
    await expect(owner.getByRole('link', { name: '审计项目' })).toBeVisible()
    await owner.goForward()
    await expect(panel(owner).getByRole('button', { name: '离开项目', exact: true })).toBeVisible()
    await expect(owner.getByLabel('Signing Secret')).toHaveCount(0)
    expect(await owner.evaluate(() => document.body.textContent?.includes('whsec_'))).toBe(false)
    expect(targetRequests).toBe(0)
  } finally {
    await Promise.all([owner.close(), member.close()])
  }
})

test('投递管理支持组合筛选、分页时间线、死信重放和成员只读', async ({ browser, request }, info) => {
  const owner = await browser.newPage()
  const member = await browser.newPage()
  const password = randomBytes(18).toString('hex')
  const email = 'delivery-owner@example.com'
  const reader = 'delivery-member@example.com'
  try {
    const headers = await account(request, email, password)
    const memberHeaders = await account(request, reader, password)
    const org = await request.post(apiOrigin + '/v1/organisations', { headers, data: { name: '投递小组' } })
    const orgPath = '/organisations/' + (await org.json()).id
    const invite = await request.post(apiOrigin + '/v1' + orgPath + '/invites', { headers, data: { email: reader } })
    expect((await request.post(apiOrigin + '/v1/me/organisation-invites/' + (await invite.json()).id + '/accept', { headers: memberHeaders })).status()).toBe(204)
    const result = await request.post(apiOrigin + '/v1' + orgPath + '/projects', { headers, data: { name: '支付通知' } })
    const projectId = (await result.json()).id
    expect(projectId).toMatch(/^[a-f0-9-]{36}$/)
    const path = orgPath + '/projects/' + projectId
    const api = apiOrigin + '/v1' + path
    const target = 'https://orders.example.invalid/original'
    const created = await request.post(api + '/endpoints', { headers, data: { name: '支付回调', target_url: target } })
    const id = (await created.json()).id
    expect((await request.post(api + '/endpoints/' + id + '/subscription', { headers, data: { event_types: ['*'] } })).status()).toBe(201)
    for (let i = 0; i < 21; i++) {
      const response = await request.post(api + '/events', {
        headers: { ...headers, 'Idempotency-Key': 'delivery-' + i },
        data: { event_type: i < 18 ? 'order.paid' : 'order.created', data: { i } },
      })
      expect(response.status()).toBe(202)
    }
    expect((await request.patch(api + '/endpoints/' + id, { headers, data: { target_url: target + '/updated' } })).status()).toBe(200)
    // 仅在独立的 E2E 项目准备跨代历史，不启动消费者，不向外部目标发送请求。
    compose('exec', '-T', 'postgres', 'psql', '-U', 'verify', '-d', 'verify', '-v', 'ON_ERROR_STOP=1', '-c', `
      BEGIN;
      CREATE TEMP TABLE fixture AS SELECT d.id FROM event_deliveries d JOIN events ev ON d.event_id=ev.id
        WHERE ev.project_id='${projectId}' AND ev.event_type='order.paid';
      UPDATE event_deliveries SET generation=6,retry_count=5,status='dead_letter' WHERE id IN (SELECT id FROM fixture);
      UPDATE outbox_events SET status='closed' WHERE delivery_id IN (SELECT id FROM fixture);
      INSERT INTO outbox_events (delivery_id,generation,status) SELECT id,n,'closed' FROM fixture,generate_series(2,6) AS n;
      INSERT INTO delivery_attempts (delivery_id,generation,attempt_number,status,http_status_code,response_body,error_message,duration_ms,completed_at)
        SELECT id,n,n,CASE WHEN n=1 THEN 'unknown' ELSE 'failed' END,CASE WHEN n>1 THEN 503 END,
          CASE WHEN n>1 THEN '[redacted]' END,CASE WHEN n=1 THEN 'timeout' ELSE 'http_status' END,128,clock_timestamp()
        FROM fixture,generate_series(1,6) AS n;
      COMMIT;`)
    for (const [page, user] of [[owner, email], [member, reader]] as const) {
      await login(page, user, password)
      await expect(page.getByRole('heading', { name: '我的组织' })).toBeVisible()
      await page.goto(webOrigin + path + '?tab=deliveries')
      await expect(page.getByRole('tab', { name: '投递管理', selected: true })).toBeVisible()
      await expect(projectList(page, '投递').nav).toContainText('共 21 条')
    }
    const list = projectList(owner, '投递')
    const filter = owner.getByLabel('筛选事件类型')
    await owner.getByLabel('筛选端点').selectOption(id)
    await filter.fill('order.created')
    await owner.getByLabel('投递状态').selectOption('pending')
    await filter.press('Enter')
    await expect(list.nav).toContainText('共 3 条')
    await expect(owner.getByRole('button', { name: '重新投递' })).toHaveCount(0)
    await owner.getByRole('button', { name: '只看死信' }).click()
    await expect(owner.getByText('没有符合条件的投递')).toBeVisible()
    await filter.fill('order.paid')
    await filter.press('Enter')
    await expect(list.nav).toContainText('共 18 条')
    await list.goTo(2)
    await list.checkPage(Array(18).fill('order.paid'), 2, await list.pageSize())
    await owner.screenshot({ path: info.outputPath('deliveries.png') })
    const open = list.rows.first().getByRole('button', { name: '详情' })
    await open.click()
    const drawer = owner.getByRole('dialog', { name: '投递详情' })
    const timeline = drawer.getByRole('region', { name: '投递尝试' })
    await expect(timeline.locator('summary').first()).toContainText('Attempt #6')
    await timeline.locator('summary').first().click()
    const expanded = timeline.locator('details[open]')
    await expect(expanded.getByText('[redacted]')).toBeVisible()
    await expect(expanded.getByText('http_status')).toBeVisible()
    await owner.screenshot({ path: info.outputPath('timeline.png') })
    await timeline.getByRole('button', { name: '下一页' }).click()
    await expect(timeline.locator('summary').first()).toContainText('结果未知')
    await drawer.getByRole('button', { name: '重新投递' }).click()
    const confirm = owner.getByRole('dialog', { name: '确认重新投递？' })
    await expect(confirm.getByText(target, { exact: true })).toBeVisible()
    await expect(confirm).toContainText('幂等处理')
    await owner.screenshot({ path: info.outputPath('replay.png') })
    await confirm.getByRole('button', { name: '取消' }).click()
    await drawer.getByRole('button', { name: '重新投递' }).click()
    const replay = owner.waitForResponse(response => response.url().endsWith('/replay'))
    await confirm.getByRole('button', { name: '确认重放' }).click()
    const accepted = await replay
    expect(accepted.request().postDataJSON()).toEqual({ generation: 6 })
    expect(accepted.status()).toBe(202)
    await expect(owner.getByText('已加入投递队列')).toBeVisible()
    await expect(drawer.getByText('等待投递', { exact: true })).toBeVisible()
    await expect(drawer.getByRole('button', { name: '重新投递' })).toHaveCount(0)
    await expect(timeline.locator('summary').first()).toContainText('Attempt #6')
    await drawer.getByRole('button', { name: '关闭', exact: true }).click()
    await expect(list.nav).toContainText('共 17 条')
    await expect(list.nav).toContainText('第 2 页')
    await expect(filter).toHaveValue('order.paid')
    await expect(owner.getByLabel('筛选端点')).toHaveValue(id)
    await owner.getByRole('button', { name: '刷新投递列表' }).click()
    await expect(list.nav).toContainText('第 2 页')
    // 等待自适应分页按新行高完成测量，再检查移动端整页可见性。
    const memberList = projectList(member, '投递')
    const desktopSize = await memberList.pageSize()
    const resized = member.waitForResponse(response => {
      const url = new URL(response.url())
      return url.pathname.endsWith('/deliveries') && Number(url.searchParams.get('limit')) < desktopSize
    })
    await member.setViewportSize({ width: 390, height: 844 })
    await resized
    await member.getByRole('button', { name: '只看死信' }).click()
    await expect(memberList.nav).toContainText('共 17 条')
    await member.screenshot({ path: info.outputPath('mobile-delivery.png') })
    await expect(member.getByRole('button', { name: '重新投递' })).toHaveCount(0)
    await expectProjectFits(member)
    await memberList.rows.first().getByRole('button', { name: '详情' }).click()
    await expect(member.locator('summary').first()).toContainText('HTTP 503')
    await expect(member.getByRole('button', { name: '重新投递' })).toHaveCount(0)

    // 暂停列表行的提交，让另一会话先重放同一代，验证旧页面不能重复入队。
    await list.rows.first().getByRole('button', { name: '重新投递' }).click()
    let resume!: () => void
    const gate = new Promise<void>(resolve => { resume = resolve })
    const replayPath = '**/deliveries/*/replay'
    await owner.route(replayPath, async route => { await gate; await route.continue() }, { times: 1 })
    const submitted = owner.waitForRequest(replayPath)
    const conflict = owner.waitForResponse(replayPath)
    try {
      await confirm.getByRole('button', { name: '确认重放' }).click()
      const pending = await submitted
      await expect(confirm.getByRole('button', { name: '正在提交…' })).toBeDisabled()
      await expect(confirm.getByRole('button', { name: '取消' })).toBeDisabled()
      const other = await request.post(apiOrigin + new URL(pending.url()).pathname, { headers, data: { generation: 6 } })
      expect(other.status()).toBe(202)
    } finally { resume() }
    expect((await conflict).status()).toBe(409)
    await expect(owner.getByText('投递状态或代次已变化，请查看最新记录。')).toBeVisible()
    await expect(list.nav).toContainText('共 16 条')
    await expect(list.nav).toContainText('第 2 页')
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
    let subscriptionReads = 0
    owner.on('request', request => {
      if (request.method() === 'GET' && new URL(request.url()).pathname === path) subscriptionReads++
    })
    await Promise.all([login(owner, ownerEmail, password), login(member, memberEmail, password)])
    await Promise.all([owner, member].map(async page => {
      await expect(page.getByRole('heading', { name: '我的组织' })).toBeVisible()
      await page.goto(webOrigin + detail)
      await page.getByRole('button', { name: '订单通知', exact: true }).click()
      await expect(page.getByRole('dialog', { name: '端点详情' })).toContainText('订单通知')
      if (page === owner) expect(subscriptionReads).toBe(0)
      await page.getByRole('tab', { name: '事件订阅' }).click()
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
    const drawer = owner.getByRole('dialog', { name: '端点详情' })
    const basic = drawer.getByRole('tab', { name: '基本信息' })
    const subscriptions = drawer.getByRole('tab', { name: '事件订阅' })
    const endpoint = drawer.getByRole('switch', { name: '订单通知 启用状态' })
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
    await basic.click()
    await expect(endpoint).toBeChecked()
    await subscriptions.click()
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
    await basic.click()
    await endpoint.click()
    await owner.getByRole('button', { name: '确认停用' }).click()
    await expect(endpoint).not.toBeChecked()
    await subscriptions.click()
    await expect(panel.getByText(/端点已停用/)).toBeVisible()
    await expect(toggle).toBeChecked()
    await member.reload()
    await member.getByRole('button', { name: '订单通知', exact: true }).click()
    await member.getByRole('tab', { name: '事件订阅' }).click()
    await expect(readOnly.getByText('全部事件', { exact: true })).toBeVisible()
    await expect(readOnly.getByText('已启用', { exact: true })).toBeVisible()
    await expect(readOnly.getByRole('switch')).toHaveCount(0)
    await expect(readOnly.getByRole('button')).toHaveCount(0)
    await basic.click()
    await endpoint.click()
    await expect(endpoint).toBeChecked()
    await subscriptions.click()
    await expect(toggle).toBeChecked()
    await expect(panel.getByText(/端点已停用/)).toHaveCount(0)
    expect(subscriptionReads).toBe(1)

    // 在另一会话抢先创建订阅，原页面应读回实际配置。
    await drawer.getByRole('button', { name: '关闭', exact: true }).click()
    await owner.getByRole('button', { name: '库存通知', exact: true }).click()
    await subscriptions.click()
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

// 大对象只在业务数据内滚动，抽屉标题、关闭按钮和标签始终留在视口内。
async function checkEventData(page: Page) {
  const drawer = page.getByRole('dialog', { name: '事件详情' })
  await drawer.getByRole('tab', { name: '业务数据' }).click()
  const json = drawer.locator('pre')
  await expect(json).toContainText('"order_id": 9007199254740993')
  await expect(json).toContainText('记录-199')
  expect(await json.evaluate(element => {
    element.scrollTop = element.scrollHeight
    return element.scrollTop
  })).toBeGreaterThan(0)
  await expect(drawer).toBeInViewport({ ratio: 1 })
  await expect(drawer.getByRole('button', { name: '关闭', exact: true })).toBeInViewport({ ratio: 1 })
  await expect(drawer.getByRole('tab', { name: '基本信息' })).toBeInViewport({ ratio: 1 })
  await expectProjectFits(page)
}

test('事件创建、丢失响应后幂等重试、分页筛选、投递快照与成员只读', async ({ browser, request }) => {
  const owner = await browser.newPage()
  const member = await browser.newPage()
  const password = randomBytes(18).toString('hex')
  const email = 'owner-events@example.com'
  const memberEmail = 'member-events@example.com'
  try {
    const [headers, memberHeaders] = await Promise.all([
      account(request, email, password), account(request, memberEmail, password),
    ])
    const org = await request.post(apiOrigin + '/v1/organisations', { headers, data: { name: '事件小组' } })
    expect(org.status()).toBe(201)
    const organisation = '/organisations/' + (await org.json()).id
    const invite = await request.post(apiOrigin + '/v1' + organisation + '/invites', { headers, data: { email: memberEmail } })
    expect(invite.status()).toBe(201)
    const accept = apiOrigin + '/v1/me/organisation-invites/' + (await invite.json()).id + '/accept'
    expect((await request.post(accept, { headers: memberHeaders })).status()).toBe(204)
    const project = await request.post(apiOrigin + '/v1' + organisation + '/projects', { headers, data: { name: '订单' } })
    expect(project.status()).toBe(201)
    const path = organisation + '/projects/' + (await project.json()).id
    const api = '/v1' + path
    const target = 'https://orders.example.invalid/old'
    const endpoints = new Map<string, string>()
    for (let i = 1; i <= 21; i++) {
      const name = '订单通知-' + i
      const result = await request.post(apiOrigin + api + '/endpoints', { headers, data: { name, target_url: target } })
      expect(result.status()).toBe(201)
      const endpoint = apiOrigin + api + '/endpoints/' + (await result.json()).id
      endpoints.set(name, endpoint)
      const subscription = await request.post(endpoint + '/subscription', { headers, data: { event_types: ['order.paid'] } })
      expect(subscription.status()).toBe(201)
    }

    await login(owner, email, password)
    await expect(owner.getByRole('heading', { name: '我的组织' })).toBeVisible()
    await owner.setViewportSize({ width: 1366, height: 768 })
    let eventReads = 0
    let endpointReads = 0
    let deliveryReads = 0
    owner.on('request', request => {
      if (request.method() !== 'GET') return
      const { pathname } = new URL(request.url())
      if (pathname === api + '/events') eventReads++
      if (pathname === api + '/endpoints') endpointReads++
      if (pathname.endsWith('/deliveries')) deliveryReads++
    })
    await owner.goto(webOrigin + path)
    const endpointTab = owner.getByRole('tab', { name: '端点管理' })
    const eventTab = owner.getByRole('tab', { name: '事件管理' })
    await expect(endpointTab).toHaveAttribute('aria-selected', 'true')
    const endpointList = projectList(owner, '端点')
    const endpointSize = await endpointList.pageSize()
    const endpointNames = Array.from(endpoints.keys()).reverse()
    await endpointList.next.click()
    await endpointList.checkPage(endpointNames, 2, endpointSize)
    expect(eventReads).toBe(0)
    await eventTab.click()
    await expect(owner).toHaveURL(webOrigin + path + '?tab=events')
    const panel = owner.getByRole('region', { name: '事件管理' })
    const detail = owner.getByRole('dialog', { name: '事件详情' })
    const close = detail.getByRole('button', { name: '关闭', exact: true })
    const create = panel.getByRole('button', { name: '创建事件' })
    const form = owner.getByRole('dialog', { name: '创建事件' })
    const key = form.getByLabel('幂等键')
    const data = form.getByLabel('业务数据（JSON）')
    const submit = form.getByRole('button', { name: '提交事件' })
    await expect(panel.getByText('暂无事件')).toBeVisible()
    expect(eventReads).toBe(1)
    await create.click()
    const originalKey = await key.inputValue()
    expect(originalKey).toMatch(/^[a-f0-9-]{36}$/)
    await form.getByLabel('事件类型').fill(' order.paid ')
    await data.fill('[]')
    await submit.click()
    await expect(form.getByRole('alert')).toContainText('JSON 对象')
    await data.fill('{"order_id":')
    await form.getByRole('button', { name: '格式化 JSON' }).click()
    await expect(form.getByRole('alert')).toContainText('JSON 格式不正确')
    const lines = Array.from({ length: 200 }, (_, i) => '记录-' + i)
    await data.fill('{"order_id":9007199254740993,"items":[{"name":"a, {b}"}],"lines":' + JSON.stringify(lines) + '}')
    await form.getByRole('button', { name: '格式化 JSON' }).click()
    const formatted = await data.inputValue()
    expect(formatted).toContain('\n  "order_id": 9007199254740993')
    expect(formatted).toContain('"name": "a, {b}"')

    // 让 API 真正提交事务，只丢弃浏览器收到的首次响应。
    let eventId = ''
    await owner.route(webOrigin + api + '/events', async route => {
      const res = await route.fetch()
      expect(res.status()).toBe(202)
      eventId = (await res.json()).id
      await route.abort('failed')
    }, { times: 1 })
    await submit.click()
    await expect(form.getByRole('alert')).toContainText('请求未完成')
    await expect(data).toHaveValue(formatted)
    await expect(key).toHaveValue(originalKey)
    const retry = owner.waitForResponse(webOrigin + api + '/events')
    await submit.click()
    expect((await retry).status()).toBe(200)
    await expect(detail.getByRole('heading', { name: '事件详情' })).toBeVisible()
    await expect(detail.getByRole('tab', { name: '基本信息', selected: true })).toBeVisible()
    await expect(detail.getByText(eventId, { exact: true })).toBeVisible()
    await expect(detail.getByText(originalKey)).toBeVisible()
    await expect(detail.getByText('21', { exact: true })).toBeVisible()
    await checkEventData(owner)
    await owner.bringToFront()
    await owner.context().grantPermissions(['clipboard-read', 'clipboard-write'], { origin: webOrigin })
    await detail.getByRole('button', { name: '复制 JSON' }).click()
    await expect(owner.getByText('JSON 已复制。', { exact: true })).toBeVisible()
    const copied = await owner.evaluate(() => navigator.clipboard.readText())
    expect(copied.replace(/\r\n/g, '\n')).toBe(await detail.locator('pre').textContent())
    expect(deliveryReads).toBe(0)
    await detail.getByRole('tab', { name: '投递记录（21）' }).click()
    const deliveries = detail.getByRole('region', { name: '投递记录' })
    // 同一事务生成的投递按随机 ID 倒序排列，使用真实接口一次读全作为分页对照。
    const all = await request.get(apiOrigin + api + '/events/' + eventId + '/deliveries?limit=100', { headers })
    expect(all.status()).toBe(200)
    const names: string[] = (await all.json()).map((row: { endpoint_name: string }) => row.endpoint_name)
    expect([...names].sort()).toEqual([...endpointNames].sort())
    const deliveryList = projectList(owner, '投递')
    const tail = await deliveryList.checkAllPages(names)
    await deliveryList.goTo(1)
    await deliveryList.checkPage(names, 1, tail.size)
    await deliveryList.goTo(tail.last)
    await deliveryList.checkPage(names, tail.last, tail.size)
    const endpoint = deliveries.getByRole('button', { name: /^订单通知-/ }).last()
    const selected = await endpoint.innerText()
    expect((await request.patch(endpoints.get(selected)!, { headers, data: { target_url: target + '/new' } })).status()).toBe(200)
    await endpoint.click()
    await expect(deliveries.getByRole('heading', { name: '投递详情' })).toBeVisible()
    for (const text of [eventId, selected, target, '等待投递']) await expect(deliveries.getByText(text, { exact: true })).toBeVisible()
    await deliveries.getByRole('button', { name: '返回投递列表' }).click()
    await deliveryList.checkPage(names, tail.last, tail.size)
    await expect(endpoint).toBeFocused()
    await close.click()
    const eventList = projectList(owner, '事件')
    const { rows } = eventList
    await expect(rows).toHaveCount(1)
    await create.click()
    await form.getByLabel('事件类型').fill('order.void')
    await key.fill(originalKey)
    await submit.click()
    await expect(form.getByRole('alert')).toContainText('幂等键已用于其他内容')
    await expect(key).toHaveValue(originalKey)
    await expect(form.getByLabel('事件类型')).toHaveValue('order.void')
    await key.fill('manual-key')
    const manual = owner.waitForResponse(webOrigin + api + '/events')
    await submit.click()
    const result = await manual
    expect(result.status()).toBe(202)
    const eventIDs: string[] = [(await result.json()).id, eventId]
    await detail.getByRole('tab', { name: '投递记录（0）' }).click()
    await expect(detail.getByText('该事件未匹配到任何订阅')).toBeVisible()

    for (let i = 0; i < 19; i++) {
      const res = await request.post(apiOrigin + api + '/events', {
        headers: { ...headers, 'Idempotency-Key': 'page-' + i }, data: { event_type: 'order.void', data: { i } },
      })
      expect(res.status()).toBe(202)
      eventIDs.unshift((await res.json()).id)
    }
    await close.click()
    // 关闭抽屉保留列表，重置后获取其他会话新建的事件。
    await panel.getByRole('button', { name: '重置' }).click()
    const { size } = await eventList.checkAllPages(eventIDs)
    await expect(rows.last()).toContainText(eventId)
    const filter = panel.getByLabel('筛选事件类型')
    await filter.fill('ORDER.PAID')
    await filter.press('Enter')
    await expect(panel.getByText('没有符合条件的事件')).toBeVisible()
    await expect(eventList.nav).toContainText('共 0 页')
    await expect(eventList.next).toBeDisabled()
    await expect(eventList.previous).toBeDisabled()
    await filter.fill('order.void')
    await filter.press('Enter')
    const voidIDs = eventIDs.slice(0, -1)
    await eventList.checkPage(voidIDs, 1, size)
    await eventList.next.click()
    await eventList.checkPage(voidIDs, 2, size)

    // 非法页码不发请求；合法跳转直接读取目标页，沿用已提交的筛选条件。
    const beforeJump = eventReads
    const last = Math.ceil(voidIDs.length / size)
    for (const invalid of ['', '0', '-1', '2.5', 'abc', String(last + 1)]) {
      await eventList.input.fill(invalid)
      await eventList.input.press('Enter')
      await expect(eventList.nav).toContainText('第 2 页')
    }
    expect(eventReads).toBe(beforeJump)
    await eventList.input.fill(String(last))
    await eventList.input.press('Enter')
    await eventList.checkPage(voidIDs, last, size)
    expect(eventReads).toBe(beforeJump + 1)
    await eventList.goTo(2)
    await eventList.checkPage(voidIDs, 2, size)
    expect(eventReads).toBe(beforeJump + 2)

    // 项目标签各自保留页码和筛选，浏览器前进、后退也复用已加载的列表。
    const reads = [endpointReads, eventReads]
    await owner.goBack()
    await expect(endpointTab).toHaveAttribute('aria-selected', 'true')
    await endpointList.checkPage(endpointNames, 2, endpointSize)
    await owner.goForward()
    await expect(eventTab).toHaveAttribute('aria-selected', 'true')
    await expect(filter).toHaveValue('order.void')
    await eventList.checkPage(voidIDs, 2, size)
    expect([endpointReads, eventReads]).toEqual(reads)

    await filter.fill('order.paid')
    await filter.press('Enter')
    await expect(rows).toHaveCount(1)
    await expect(eventList.nav).toContainText('共 1 页')
    await rows.getByRole('button', { name: eventId }).click()
    await expect(detail.getByText(originalKey)).toBeVisible()
    await owner.keyboard.press('Escape')
    await expect(detail).toBeHidden()
    await expect(rows.getByRole('button', { name: eventId })).toBeFocused()
    await expect(filter).toHaveValue('order.paid')
    await owner.reload()
    await expect(eventTab).toHaveAttribute('aria-selected', 'true')
    await eventList.checkPage(eventIDs, 1, size)
    expect(endpointReads).toBe(reads[0])
    await owner.setViewportSize({ width: 1920, height: 1080 })
    await expect.poll(eventList.pageSize).toBeGreaterThan(size)
    await eventList.checkAllPages(eventIDs)
    await rows.getByRole('button', { name: eventId }).click()
    await detail.getByRole('tab', { name: '投递记录（21）' }).click()
    const large = await deliveryList.checkAllPages(names)
    expect(large.size).toBeGreaterThan(tail.size)
    await close.click()

    // 窄屏下包含创建入口，横屏时仍留出至少一条记录和可用的分页栏。
    await owner.setViewportSize({ width: 320, height: 568 })
    await expect.poll(eventList.pageSize).toBeLessThan(size)
    await expect(panel.getByRole('button', { name: '创建事件' })).toBeInViewport({ ratio: 1 })
    await expectProjectFits(owner)
    const narrowSize = await eventList.pageSize()
    await eventList.goTo(1)
    await eventList.checkPage(eventIDs, 1, narrowSize)
    await owner.setViewportSize({ width: 568, height: 320 })
    await expect.poll(eventList.pageSize).toBeLessThan(narrowSize)
    await expect(rows.last()).toBeInViewport({ ratio: 1 })
    await expect(panel.getByRole('navigation', { name: '事件分页' })).toBeInViewport({ ratio: 1 })
    await expectProjectFits(owner)

    await login(member, memberEmail, password)
    await expect(member.getByRole('heading', { name: '我的组织' })).toBeVisible()
    await member.setViewportSize({ width: 375, height: 812 })
    await member.goto(webOrigin + path + '?tab=events')
    const readOnly = member.getByRole('region', { name: '事件管理' })
    const mobile = projectList(member, '事件')
    await mobile.checkAllPages(eventIDs)
    await expect(readOnly.getByRole('button', { name: '创建事件' })).toHaveCount(0)
    await readOnly.getByLabel('筛选事件类型').fill('order.paid')
    await readOnly.getByRole('button', { name: '筛选' }).click()
    await expect(mobile.rows).toHaveCount(1)
    await expect(mobile.rows.getByRole('button', { name: eventId })).toBeVisible()
    await mobile.rows.getByRole('button', { name: '详情' }).click()
    const memberDetail = member.getByRole('dialog', { name: '事件详情' })
    await expect(memberDetail.getByText(originalKey)).toBeVisible()
    await checkEventData(member)
    await memberDetail.getByRole('tab', { name: '投递记录（21）' }).click()
    const mobileDeliveries = projectList(member, '投递')
    await mobileDeliveries.checkAllPages(names)
    await mobileDeliveries.rows.first().getByRole('button', { name: '详情' }).click()
    await expect(memberDetail.getByRole('heading', { name: '投递详情' })).toBeVisible()
    expect(await memberDetail.evaluate(element => element.scrollWidth <= element.clientWidth)).toBe(true)
    await memberDetail.getByRole('button', { name: '关闭', exact: true }).click()
    expect(await readOnly.evaluate(element => element.scrollWidth <= element.clientWidth)).toBe(true)
  } finally {
    await Promise.all([owner.close(), member.close()])
  }
})

test('项目 API Keys 仅创建者可见，密钥只展示一次并支持复制、接入与撤销', async ({ browser, request }) => {
  const owner = await browser.newPage()
  const member = await browser.newPage()
  const password = randomBytes(18).toString('hex')
  const ownerEmail = 'owner-api-keys@example.com'
  const memberEmail = 'member-api-keys@example.com'
  const secretPattern = /hlk_[A-Za-z0-9_-]{16}\.[A-Za-z0-9_-]{43}/
  let leaked = false
  owner.on('console', entry => { if (secretPattern.test(entry.text())) leaked = true })
  owner.on('request', req => { if (secretPattern.test(req.url())) leaked = true })
  try {
    const [headers, memberHeaders] = await Promise.all([
      account(request, ownerEmail, password), account(request, memberEmail, password),
    ])
    const org = await request.post(apiOrigin + '/v1/organisations', { headers, data: { name: '接入小组' } })
    expect(org.status()).toBe(201)
    const organisation = '/organisations/' + (await org.json()).id
    const invite = await request.post(apiOrigin + '/v1' + organisation + '/invites', { headers, data: { email: memberEmail } })
    expect(invite.status()).toBe(201)
    const accept = apiOrigin + '/v1/me/organisation-invites/' + (await invite.json()).id + '/accept'
    expect((await request.post(accept, { headers: memberHeaders })).status()).toBe(204)
    const project = await request.post(apiOrigin + '/v1' + organisation + '/projects', { headers, data: { name: '订单接入' } })
    expect(project.status()).toBe(201)
    const detail = organisation + '/projects/' + (await project.json()).id
    const collection = '/v1' + detail + '/api-keys'
    let memberReads = 0
    member.on('request', req => { if (new URL(req.url()).pathname === collection) memberReads++ })
    await Promise.all([login(owner, ownerEmail, password), login(member, memberEmail, password)])
    for (const page of [owner, member]) await expect(page.getByRole('heading', { name: '我的组织' })).toBeVisible()
    await member.goto(webOrigin + detail + '?tab=api-keys')
    await expect(member.getByRole('tab', { name: '端点管理' })).toBeVisible()
    await expect(member.getByRole('tab', { name: 'API Keys' })).toHaveCount(0)
    await expect(member.getByRole('button', { name: '创建密钥' })).toHaveCount(0)

    await owner.goto(webOrigin + detail)
    await owner.getByRole('tab', { name: 'API Keys' }).click()
    const panel = owner.getByRole('region', { name: 'API Keys' })
    const nav = panel.getByRole('navigation', { name: 'API Key分页' })
    await expect(nav).toContainText('共 0 条')
    // 仅在页面内比对复制内容，替身不保留密钥，也不会写入宿主机剪贴板。
    await owner.evaluate(() => {
      let result = ''
      Object.defineProperty(navigator, 'clipboard', { value: {
        async writeText(value: string) {
          const key = document.querySelector('[aria-label="完整 API Key"]')?.textContent
          if (key) result = value === key ? 'key' : 'invalid'
          else result = value.includes('curl') && value.includes('/v1/events') && value.includes('HOOKLANE_API_KEY')
            && value.includes('Idempotency-Key') && !value.includes('hlk_') ? 'example' : 'invalid'
        },
        async readText() { return result },
      } })
    })
    await panel.getByRole('button', { name: '接入示例' }).click()
    const example = owner.getByRole('dialog', { name: '接入示例' })
    await example.getByRole('button', { name: '复制示例' }).click()
    expect(await owner.evaluate(() => navigator.clipboard.readText())).toBe('example')
    await example.getByRole('button', { name: '关闭', exact: true }).click()

    await panel.getByRole('button', { name: '创建密钥' }).click()
    const form = owner.getByRole('dialog', { name: '创建密钥' })
    await form.getByLabel('密钥名称').fill('order-service')
    const validity = form.getByLabel('有效期', { exact: true })
    await validity.selectOption({ label: '自定义时间' })
    await expect(form.getByLabel('过期时间')).toBeVisible()
    await validity.selectOption({ label: '7 天' })
    const creation = owner.waitForResponse(res => res.request().method() === 'POST' && new URL(res.url()).pathname === collection)
    await form.getByRole('button', { name: '创建密钥' }).click()
    const response = await creation
    expect(response.status()).toBe(201)
    expect(response.headers()['cache-control']).toContain('no-store')
    const created = owner.getByRole('dialog', { name: '密钥已创建' })
    await expect(created.getByText('请妥善保存此密钥，关闭窗口后将无法再次查看。')).toBeVisible()
    await created.getByRole('button', { name: '复制密钥' }).click()
    expect(await owner.evaluate(() => navigator.clipboard.readText())).toBe('key')
    // 浏览器直接使用弹窗中显示的密钥，测试进程只拿到公开前缀和接入结果。
    const result = await created.getByLabel('完整 API Key').evaluate(async element => {
      const key = element.textContent ?? ''
      const match = /^(hlk_[A-Za-z0-9_-]{16})\.[A-Za-z0-9_-]{43}$/.exec(key)
      if (!match) throw new Error('一次性密钥格式不正确')
      const stored = [localStorage, sessionStorage].some(storage => JSON.stringify(storage).includes(key))
      const submitted = await fetch('/v1/events', {
        method: 'POST',
        headers: { Authorization: 'Bearer ' + key, 'Content-Type': 'application/json', 'Idempotency-Key': 'e2e-order-paid' },
        body: JSON.stringify({ event_type: 'order.paid', data: { order_id: 'E2E-101' } }),
      })
      return { prefix: match[1], stored, status: submitted.status }
    })
    await created.getByRole('button', { name: '关闭', exact: true }).click()
    expect(result.stored).toBe(false)
    expect(result.status).toBe(202)
    await expect(owner.getByLabel('完整 API Key')).toHaveCount(0)
    const row = panel.getByRole('list', { name: 'API Key 列表' }).getByRole('listitem').filter({ hasText: 'order-service' })
    await expect(row).toContainText(result.prefix)
    await expect(row.getByText('有效', { exact: true })).toBeVisible()
    await expect(nav).toContainText('共 1 条')
    expect(secretPattern.test(await owner.locator('body').textContent() ?? '')).toBe(false)

    const revoke = row.getByRole('button', { name: '撤销' })
    const confirm = owner.getByRole('dialog', { name: '撤销密钥' })
    await revoke.click()
    await confirm.getByRole('button', { name: '取消' }).click()
    await expect(revoke).toBeEnabled()
    await revoke.click()
    const revocation = owner.waitForResponse(res => res.request().method() === 'POST' && res.url().endsWith('/revoke'))
    await confirm.getByRole('button', { name: '确认撤销' }).click()
    expect((await revocation).status()).toBe(204)
    await expect(row).toContainText('已撤销')
    await owner.setViewportSize({ width: 375, height: 812 })
    await owner.reload()
    await expect(row).toContainText('已撤销')
    await expect(revoke).toHaveCount(0)
    await expectProjectFits(owner)
    expect(secretPattern.test(await owner.locator('body').textContent() ?? '')).toBe(false)
    expect(memberReads).toBe(0)
    expect(leaked || secretPattern.test(compose('logs', '--no-color', 'server'))).toBe(false)
  } finally {
    await Promise.all([owner.close(), member.close()])
  }
})
