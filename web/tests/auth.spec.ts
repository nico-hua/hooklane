import { test, expect, type Page } from '@playwright/test'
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
    await recipient.fill(emailB)
    await send.click()
    await expect(alice.getByRole('alert')).toHaveText('该用户已有待处理的邀请。')
    await respond(bob, orgA, emailA, true)
    await expect(bob.getByText(orgA, { exact: true })).toBeVisible()
    await expect(card(bob, orgA).locator('.organisation-heading').getByText('成员', { exact: true })).toBeVisible()
    await expect(bob.getByRole('button', { name: '发送邀请', exact: true })).toHaveCount(0)
    await send.click()
    await expect(alice.getByRole('alert')).toHaveText('该用户已经是组织成员。')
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

test('创建者管理项目、成员只读、组织切换及详情直达', async ({ browser, request }) => {
  const alice = await browser.newPage()
  const bob = await browser.newPage()
  const password = randomBytes(18).toString('hex')
  const emailA = 'alice-projects@example.com'
  const emailB = 'bob-projects@example.com'

  // 用公开接口准备两个组织及成员关系，浏览器使用各自真实登录产生的会话。
  async function account(email: string) {
    const data = { email, password }
    const registered = await request.post(apiOrigin + '/v1/auth/register', { data })
    expect(registered.status()).toBe(201)
    const login = await request.post(apiOrigin + '/v1/auth/login', { data })
    expect(login.status()).toBe(200)
    return { Authorization: 'Bearer ' + (await login.json()).access_token }
  }
  async function login(page: Page, email: string) {
    await page.goto(webOrigin)
    await page.getByLabel('邮箱', { exact: true }).fill(email)
    await page.getByLabel('密码', { exact: true }).fill(password)
    await page.getByRole('button', { name: '登录账户' }).click()
  }
  function enterProjects(page: Page, organisation: string) {
    return page.locator('.organisation-card').filter({ has: page.getByRole('heading', { name: organisation, exact: true }) })
      .getByRole('link', { name: '项目列表' }).click()
  }
  try {
    const [a, b] = await Promise.all([account(emailA), account(emailB)])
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

    await Promise.all([login(alice, emailA), login(bob, emailB)])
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
    const newName = alice.getByLabel('新项目名称')
    await newName.fill('月末核对')
    const conflict = alice.waitForResponse(res => res.request().method() === 'PATCH' && res.url().includes('/projects/'))
    await alice.getByRole('button', { name: '保存名称' }).click()
    expect((await conflict).status()).toBe(409)
    await expect(newName).toHaveValue('月末核对')
    await expect(alice.getByText('本组织已存在同名项目', { exact: true })).toBeVisible()
    await newName.fill('支付生产')
    await alice.getByRole('button', { name: '保存名称' }).click()
    await alice.getByRole('link', { name: '支付生产', exact: true }).click()
    const detail = alice.url()
    expect(new URL(detail).pathname).toMatch(new RegExp('^/organisations/' + orgA + '/projects/[0-9a-f-]{36}$'))
    await alice.reload()
    await expect(alice.getByRole('heading', { name: '支付生产', exact: true })).toBeVisible()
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
