import { expect, test } from '@playwright/test'
import { defaultProviders } from '../src/providers'
import type { ProviderMeta } from '../src/types'

const aliyunOnlyProviders: ProviderMeta[] = defaultProviders

const lightsailProvider: ProviderMeta = {
  id: 'aws_lightsail',
  name: 'AWS 光帆',
  enabled: true,
  capabilities: {
    traffic_monitor: true,
    quota_scope: 'instance',
    balance_query: false,
    instance_power: true,
    scheduled_power: false,
    spot_keep_alive: false,
    threshold_stop: true,
    dns_linkage: true,
    usage_split_in_out: true,
    ip_rotate: true,
    period_label: 'UTC 自然月',
    quota_unit: 'GB',
  },
  credentials: [
    { key: 'access_key_id', label: 'Access Key ID', secret: false, placeholder: 'AKIA…' },
    { key: 'access_key_secret', label: 'Secret Access Key', secret: true, placeholder: '输入 Secret' },
  ],
  regions: [
    { value: 'ap-northeast-1', label: '亚太 · 东京 (ap-northeast-1)' },
    { value: 'us-east-1', label: '美东 · 弗吉尼亚 (us-east-1)' },
  ],
  instance_label: '实例名称',
  instance_placeholder: 'web-1',
  site_type_enabled: false,
  shutdown_mode_enabled: false,
  quota_mode: 'auto',
}

const allEnabledProviders: ProviderMeta[] = [...aliyunOnlyProviders, lightsailProvider]
const providersWithDisabledLightsail: ProviderMeta[] = [...aliyunOnlyProviders, { ...lightsailProvider, enabled: false }]

const config = {
  traffic_threshold: 95,
  enable_schedule_notification: false,
  shutdown_mode: 'KeepCharging',
  threshold_action: 'stop_and_notify',
  keep_alive: false,
  api_interval: 600,
  enable_billing: true,
  timezone: 'Asia/Shanghai',
  enable_daily_report: false,
  daily_report_time: '22:00',
  notifications: {
    email: { enabled: false, to: '', host: '', port: 465, username: '', password_configured: false, security: 'ssl' },
    telegram: { enabled: false, token_configured: false, chat_id: '', proxy_type: 'none', proxy_url: '', proxy_ip: '', proxy_port: '', proxy_user: '', proxy_password_configured: false },
    webhook: { enabled: false, url: '', method: 'GET', request_type: 'JSON', body: '' },
  },
  backup: {
    webdav_enabled: false, webdav_url: '', webdav_dir: 'cdt-monitor', webdav_username: '', webdav_password_configured: false,
    ftp_enabled: false, ftp_host: '', ftp_dir: 'cdt-monitor', ftp_username: '', ftp_password_configured: false,
    schedule_enabled: false, schedule_time: '03:30', retention: 7,
  },
  accounts: [{
    id: 1,
    provider: 'aliyun_cdt',
    access_key_id: 'LTAI5test',
    secret_configured: true,
    region_id: 'cn-hongkong',
    instance_id: 'i-test',
    max_traffic: 200,
    schedule_enabled: false,
    start_time: '08:00',
    stop_time: '23:30',
    remark: '香港测试节点',
    site_type: 'china',
  }],
}

const lightsailSummary = {
  id: 2,
  provider: 'aws_lightsail',
  capabilities: lightsailProvider.capabilities,
  account: 'AKIA5t***',
  remark: '光帆东京节点',
  region: 'ap-northeast-1',
  region_name: '亚太 · 东京 (ap-northeast-1)',
  flow_total: 953.674,
  flow_used: 120,
  traffic_in: 80,
  traffic_out: 40,
  static_ip: false,
  percentage: 12.58,
  threshold: 95,
  over_threshold: false,
  instance_status: 'Running',
  public_ip: '203.0.113.20',
  ip_updated_at: new Date().toISOString(),
  last_updated: new Date().toISOString(),
  stale: false,
  schedule_enabled: false,
}

async function expectNoHorizontalOverflow(page: import('@playwright/test').Page) {
  const overflow = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)
  expect(overflow).toBeLessThanOrEqual(1)
}

test('lightsail card hides billing, shows in/out split and rotate-ip action', async ({ page }, testInfo) => {
  const lightsailConfig = {
    ...config,
    accounts: [{
      id: 2,
      provider: 'aws_lightsail',
      access_key_id: 'AKIA5test',
      secret_configured: true,
      region_id: 'ap-northeast-1',
      instance_id: 'tokyo-1',
      max_traffic: 0,
      schedule_enabled: true, // 老配置残留：能力矩阵不支持，界面必须隐藏
      start_time: '08:00',
      stop_time: '23:30',
      remark: '光帆东京节点',
      site_type: 'international',
    }],
  }
  await page.route('**/api/v1/system/init-status', (route) => route.fulfill({ json: { initialized: true } }))
  await page.route('**/api/v1/status', (route) => route.fulfill({ json: { accounts: [lightsailSummary], system_last_run: new Date().toISOString() } }))
  await page.route('**/api/v1/config', (route) => route.fulfill({ json: lightsailConfig }))
  await page.route('**/api/v1/extensions', (route) => route.fulfill({ json: { extensions: [] } }))
  await page.route('**/api/v1/providers', (route) => route.fulfill({ json: { providers: allEnabledProviders } }))

  await page.setViewportSize({ width: 1440, height: 1000 })
  await page.goto('/')
  const card = page.locator('.account-card')
  await expect(card).toBeVisible()

  // 光帆不查余额：卡片不渲染账单区（即使全局开了 enable_billing）。
  await expect(card.locator('.account-billing')).toHaveCount(0)
  // 入/出向拆分：usage_split_in_out 为真时展示（↓ 入 / ↑ 出）。
  await expect(card.getByText('↓ 入 80.00 · ↑ 出 40.00 GB')).toBeVisible()
  // 换 IP：ip_rotate 为真且运行中。
  await expect(page.getByRole('button', { name: '更换公网 IP' })).toBeVisible()
  // 厂商标识 + 时间口径标签，且 AWS 光帆徽章位于 区域 → IP 按钮 之后。
  await expect(card.locator('.provider-chip')).toHaveText('AWS 光帆')
  const metaClasses = await card.locator('.account-title__meta > *').evaluateAll((els) => els.map((el) => el.className))
  expect(metaClasses).toEqual(['account-region', 'account-ip-button', 'provider-chip'])
  await expect(card.getByText('本月流量 · UTC 自然月')).toBeVisible()
  await page.screenshot({ path: testInfo.outputPath('lightsail-card.png'), fullPage: true })

  // 实例设置：定时开关机 / 保活 / 停机方式 全部按能力隐藏，并给出说明。
  await page.getByRole('button', { name: '实例设置' }).click()
  const modal = page.locator('.instance-settings-modal')
  await expect(modal).toBeVisible()
  await expect(modal.getByText('不支持定时开关机')).toBeVisible()
  await expect(modal.getByText('不支持抢占式保活')).toBeVisible()
  await expect(modal.getByText('定时任务编排')).toHaveCount(0)
  await expect(modal.getByText('默认停机方式')).toHaveCount(0)
  // 保活选择器（Segmented）应消失，只剩说明文案。
  await expect(modal.locator('label', { hasText: /^抢占式保活$/ })).toHaveCount(0)
  // 日报推送仍然可用。
  await expect(modal.getByText('参与日报推送')).toBeVisible()
  await page.screenshot({ path: testInfo.outputPath('lightsail-settings.png'), fullPage: true })
})

test('settings account editor switches provider, clears secret, and hides unsupported fields', async ({ page }, testInfo) => {
  await page.route('**/api/v1/system/init-status', (route) => route.fulfill({ json: { initialized: true } }))
  await page.route('**/api/v1/status', (route) => route.fulfill({ json: { accounts: [], system_last_run: new Date().toISOString() } }))
  await page.route('**/api/v1/config', (route) => route.fulfill({ json: config }))
  await page.route('**/api/v1/extensions', (route) => route.fulfill({ json: { extensions: [] } }))
  await page.route('**/api/v1/providers', (route) => route.fulfill({ json: { providers: allEnabledProviders } }))

  await page.setViewportSize({ width: 1440, height: 1000 })
  await page.goto('/')
  await page.getByRole('button', { name: '设置', exact: true }).click()
  await page.getByRole('button', { name: '实例', exact: true }).click()

  const editor = page.locator('.account-editor').first()
  await expect(editor).toBeVisible()
  // 默认阿里云：实例 ID 标签、定时编排、已配置 Secret 都在。
  await expect(editor.getByText('实例 ID')).toBeVisible()
  await expect(editor.locator('.schedule-orchestrator')).toHaveCount(1)
  await expect(editor.getByText(/已配置/)).toBeVisible()
  const secretInput = editor.locator('input[type="password"]')
  await secretInput.fill('old-aliyun-secret')

  // 切到 AWS 光帆：标签变「实例名称」、地域列表换成 AWS 区域、定时编排消失，且清空 secret_configured 与输入值。
  await editor.locator('select, [role="combobox"]').first().click()
  await page.getByRole('option', { name: /AWS 光帆/ }).click()
  await expect(editor.getByText('实例名称')).toBeVisible()
  await expect(editor.locator('.schedule-orchestrator')).toHaveCount(0)
  await expect(editor.getByText('不支持定时开关机')).toBeVisible()
  await expect(editor.getByText(/已配置/)).toHaveCount(0)
  await expect(editor.locator('input[type="password"]')).toHaveValue('')
  await expect(editor.locator('input[type="password"]')).not.toHaveAttribute('placeholder', '留空保持不变')
  // 站点类型对光帆无意义，隐藏。
  await expect(editor.getByText('站点类型')).toHaveCount(0)
  // 流量额度变为可留空的自动识别。
  await expect(editor.getByText('流量额度（自动识别）')).toBeVisible()
  await expect(editor.getByText('流量额度（手动覆盖）')).toHaveCount(0)
  await page.screenshot({ path: testInfo.outputPath('provider-switch.png'), fullPage: true })

  // 切回阿里云：手动模式额度恢复默认 200（不能停在 0），且 Secret 仍保持清空。
  await editor.locator('select, [role="combobox"]').first().click()
  await page.getByRole('option', { name: /阿里云 CDT/ }).click()
  await expect(editor.locator('input[type="number"]').first()).toHaveValue('200')
  await expect(editor.getByText(/已配置/)).toHaveCount(0)
  await expect(editor.locator('input[type="password"]')).toHaveValue('')
})

test('provider capability gates hold in setup wizard, general settings, and aliyun modal', async ({ page }) => {
  // 1) 安装向导紧凑模式切到光帆时，不应泄漏日报推送选项。
  await page.route('**/api/v1/system/init-status', (route) => route.fulfill({ json: { initialized: false } }))
  await page.route('**/api/v1/providers', (route) => route.fulfill({ json: { providers: allEnabledProviders } }))
  await page.setViewportSize({ width: 1440, height: 1000 })
  await page.goto('/')
  await page.locator('input[type="password"]').nth(0).fill('Visual-Test-Password-42!')
  await page.locator('input[type="password"]').nth(1).fill('Visual-Test-Password-42!')
  await page.getByRole('button', { name: '继续' }).click()
  await page.getByRole('button', { name: '继续' }).click()
  await page.locator('.account-fields [role="combobox"]').first().click()
  await page.getByRole('option', { name: /AWS 光帆/ }).click()
  await expect(page.getByText('参与日报推送')).toHaveCount(0)

  // 2) 仅配置光帆账号时，全局系统设置隐藏停机模式；阿里云实例弹窗不显示「动态 IP」。
  const lightsailOnly = {
    ...config,
    accounts: [{
      id: 2,
      provider: 'aws_lightsail',
      access_key_id: 'AKIA5test',
      secret_configured: true,
      region_id: 'ap-northeast-1',
      instance_id: 'tokyo-1',
      max_traffic: 0,
      schedule_enabled: false,
      start_time: '08:00',
      stop_time: '23:30',
      remark: '光帆东京节点',
      site_type: 'international',
    }],
  }
  await page.unrouteAll()
  await page.route('**/api/v1/system/init-status', (route) => route.fulfill({ json: { initialized: true } }))
  await page.route('**/api/v1/status', (route) => route.fulfill({
    json: {
      accounts: [{
        id: 1,
        provider: 'aliyun_cdt',
        account: 'LTAI5t***',
        remark: '香港测试节点',
        region: 'cn-hongkong',
        region_name: '中国香港',
        flow_total: 200,
        flow_used: 10,
        percentage: 5,
        threshold: 95,
        over_threshold: false,
        instance_status: 'Running',
        last_updated: new Date().toISOString(),
        stale: false,
        schedule_enabled: false,
      }],
      system_last_run: new Date().toISOString(),
    },
  }))
  await page.route('**/api/v1/config', (route) => route.fulfill({ json: lightsailOnly }))
  await page.route('**/api/v1/extensions', (route) => route.fulfill({ json: { extensions: [] } }))
  await page.route('**/api/v1/providers', (route) => route.fulfill({ json: { providers: allEnabledProviders } }))

  await page.goto('/')
  // 阿里云卡片一律不显示厂商徽章（即使光帆扩展已开启）。
  const aliCard = page.locator('.account-card', { hasText: '香港测试节点' })
  await expect(aliCard.locator('.provider-chip')).toHaveCount(0)
  const aliMetaClasses = await aliCard.locator('.account-title__meta > *').evaluateAll((els) => els.map((el) => el.className))
  expect(aliMetaClasses).toEqual(['account-region', 'account-ip-button'])

  await page.getByRole('button', { name: '实例设置' }).click()
  const modal = page.locator('.instance-settings-modal')
  await expect(modal.locator('.public-ip-context')).toHaveText('阿里云 CDT')
  await modal.getByRole('button', { name: '关闭', exact: true }).click()

  await page.getByRole('button', { name: '设置', exact: true }).click()
  await expect(page.getByText('停机模式', { exact: true })).toHaveCount(0)
})

test('fresh install wizard hides provider select when lightsail is absent, disabled, or providers API fails', async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 1000 })

  const assertWizardHidesProviderSelect = async () => {
    await page.goto('/')
    await page.locator('input[type="password"]').nth(0).fill('Visual-Test-Password-42!')
    await page.locator('input[type="password"]').nth(1).fill('Visual-Test-Password-42!')
    await page.getByRole('button', { name: '继续' }).click()
    await page.getByRole('button', { name: '继续' }).click()
    const fields = page.locator('.account-fields')
    await expect(fields).toHaveAttribute('data-provider', 'aliyun_cdt')
    await expect(fields.getByText('云厂商', { exact: true })).toHaveCount(0)
    await expect(fields.getByRole('option', { name: /AWS 光帆/ })).toHaveCount(0)
  }

  // A) 正常全新安装：providers 接口仅返回阿里云（光帆条目缺失）。
  await page.route('**/api/v1/system/init-status', (route) => route.fulfill({ json: { initialized: false } }))
  await page.route('**/api/v1/providers', (route) => route.fulfill({ json: { providers: aliyunOnlyProviders } }))
  await assertWizardHidesProviderSelect()

  // B) providers 接口返回光帆 enabled: false。
  await page.unrouteAll()
  await page.route('**/api/v1/system/init-status', (route) => route.fulfill({ json: { initialized: false } }))
  await page.route('**/api/v1/providers', (route) => route.fulfill({ json: { providers: providersWithDisabledLightsail } }))
  await assertWizardHidesProviderSelect()

  // C) providers 接口失败兜底：defaultProviders 不得泄漏 AWS 光帆，且隐藏云厂商选择框。
  let submittedSetup: { accounts?: Array<{ provider?: string }> } | null = null
  await page.unrouteAll()
  await page.route('**/api/v1/system/init-status', (route) => route.fulfill({ json: { initialized: false } }))
  await page.route('**/api/v1/providers', (route) => route.fulfill({ status: 500, json: { error: { code: 'err', message: 'boom' } } }))
  await page.route('**/api/v1/setup', (route) => {
    submittedSetup = route.request().postDataJSON() as { accounts?: Array<{ provider?: string }> }
    return route.fulfill({ json: { ok: true } })
  })
  await assertWizardHidesProviderSelect()
  // 校验提交时默认保持阿里云。
  await page.locator('.account-fields input').nth(0).fill('LTAI5test')
  await page.locator('.account-fields input[type="password"]').fill('test-secret')
  await page.locator('.account-fields input').nth(2).fill('i-test')
  await page.getByRole('button', { name: '完成安装' }).click()
  await expect.poll(() => submittedSetup).not.toBeNull()
  expect(submittedSetup?.accounts?.[0]?.provider).toBe('aliyun_cdt')
})

test('login subtitle stays aliyun CDT copy regardless of lightsail extension state', async ({ page }) => {
  for (const providers of [aliyunOnlyProviders, providersWithDisabledLightsail, allEnabledProviders]) {
    await page.unrouteAll()
    await page.route('**/api/v1/system/init-status', (route) => route.fulfill({ json: { initialized: true } }))
    await page.route('**/api/v1/status', (route) => route.fulfill({ status: 401, json: { error: { code: 'unauthorized', message: '需要登录' } } }))
    await page.route('**/api/v1/config', (route) => route.fulfill({ status: 401, json: { error: { code: 'unauthorized', message: '需要登录' } } }))
    await page.route('**/api/v1/providers', (route) => route.fulfill({ json: { providers } }))
    await page.goto('/')
    await expect(page.getByText('阿里云 CDT 流量与实例自动化控制台')).toBeVisible()
    await expect(page.getByText('多云流量与实例自动化控制台')).toHaveCount(0)
  }
})

test('lightsail extension defaults off, hides dead settings button, and toggles provider select live', async ({ page }) => {
  let lightsailEnabled = false
  let savedConfig: { accounts?: Array<{ provider?: string }> } | null = null
  const makeExtensions = () => ([
    { id: 'ddns', name: 'DDNS', description: '动态域名与实例编排', version: '1.0.0', category: 'network', enabled: false },
    { id: 'terminal', name: '在线终端', description: 'Web SSH 终端', version: '1.0.0', category: 'ops', enabled: false },
    { id: 'aws_lightsail', name: 'AWS 光帆', description: 'AWS Lightsail 实例流量监控与超限自动停机', version: '1.0.0', category: 'provider', has_settings: false, enabled: lightsailEnabled },
  ])

  await page.route('**/api/v1/system/init-status', (route) => route.fulfill({ json: { initialized: true } }))
  await page.route('**/api/v1/status', (route) => route.fulfill({ json: { accounts: [], system_last_run: new Date().toISOString() } }))
  await page.route('**/api/v1/config', (route) => {
    if (route.request().method() === 'PUT') {
      savedConfig = route.request().postDataJSON() as { accounts?: Array<{ provider?: string }> }
      return route.fulfill({ json: { ok: true } })
    }
    return route.fulfill({ json: { ...config, accounts: [] } })
  })
  await page.route('**/api/v1/providers', (route) => route.fulfill({ json: { providers: lightsailEnabled ? allEnabledProviders : providersWithDisabledLightsail } }))
  await page.route('**/api/v1/extensions', (route) => route.fulfill({ json: { extensions: makeExtensions() } }))
  await page.route('**/api/v1/extensions/aws_lightsail/enable', (route) => {
    lightsailEnabled = true
    return route.fulfill({ json: { id: 'aws_lightsail', enabled: true } })
  })
  await page.route('**/api/v1/extensions/aws_lightsail/disable', (route) => {
    lightsailEnabled = false
    return route.fulfill({ json: { id: 'aws_lightsail', enabled: false } })
  })

  await page.setViewportSize({ width: 1440, height: 1000 })
  await page.goto('/')
  await page.getByRole('button', { name: '设置', exact: true }).click()

  // 扩展页：光帆默认未启用，且无「配置」按钮。
  await page.getByRole('button', { name: '扩展', exact: true }).click()
  const lsCard = page.locator('.ext-card', { hasText: 'AWS 光帆' })
  await expect(lsCard).toBeVisible()
  await expect(lsCard.getByText('未启用')).toBeVisible()
  await expect(lsCard.getByRole('button', { name: '配置' })).toHaveCount(0)

  // 实例页初始（关闭态）：添加表单隐藏整个「云厂商」表单项，提交默认阿里云。
  await page.getByRole('button', { name: '实例', exact: true }).click()
  await expect(page.getByText('CLOUD INSTANCES')).toBeVisible()
  await page.getByRole('button', { name: '添加实例' }).click()
  let editor = page.locator('.account-editor').first()
  await expect(editor.locator('.account-fields')).toHaveAttribute('data-provider', 'aliyun_cdt')
  await expect(editor.getByText('云厂商', { exact: true })).toHaveCount(0)
  await editor.getByPlaceholder('LTAI5t…').fill('LTAI5new')
  await editor.locator('input[type="password"]').fill('new-secret')
  await editor.getByPlaceholder('i-bp…').fill('i-new')
  await page.getByRole('button', { name: '保存更改' }).click()
  await expect.poll(() => savedConfig).not.toBeNull()
  expect(savedConfig?.accounts?.[0]?.provider).toBe('aliyun_cdt')

  // 重新打开设置（保存会关闭面板），进入扩展页启用光帆。
  await page.getByRole('button', { name: '设置', exact: true }).click()
  await page.getByRole('button', { name: '扩展', exact: true }).click()
  const lsCardAfter = page.locator('.ext-card', { hasText: 'AWS 光帆' })
  await lsCardAfter.getByRole('button', { name: '启用' }).click()
  await expect(lsCardAfter.getByText('已启用')).toBeVisible()
  await expect(lsCardAfter.getByRole('button', { name: '配置' })).toHaveCount(0)

  await page.getByRole('button', { name: '实例', exact: true }).click()
  await page.getByRole('button', { name: '添加实例' }).click()
  editor = page.locator('.account-editor').first()
  await expect(editor.getByText('云厂商', { exact: true })).toBeVisible()
  await editor.locator('[role="combobox"]').first().click()
  await expect(page.getByRole('option', { name: /AWS 光帆/ })).toBeVisible()
  await page.keyboard.press('Escape')

  // 停用光帆：无需整页刷新，整个「云厂商」表单项立即隐藏。
  await page.getByRole('button', { name: '扩展', exact: true }).click()
  await lsCardAfter.getByRole('button', { name: '停用' }).click()
  await expect(lsCardAfter.getByText('未启用')).toBeVisible()

  await page.getByRole('button', { name: '实例', exact: true }).click()
  await expect(editor.getByText('云厂商', { exact: true })).toHaveCount(0)
})

test('disabled lightsail account preserves identity, disables actions/copy, locks provider select, and excludes metrics', async ({ page }, testInfo) => {
  const mixedConfig = {
    ...config,
    enable_billing: false,
    accounts: [
      {
        id: 1,
        provider: 'aliyun_cdt',
        access_key_id: 'LTAI5test',
        secret_configured: true,
        region_id: 'cn-hongkong',
        instance_id: 'i-test',
        max_traffic: 200,
        schedule_enabled: false,
        start_time: '08:00',
        stop_time: '23:30',
        remark: '香港测试节点',
        site_type: 'china',
      },
      {
        id: 2,
        provider: 'aws_lightsail',
        access_key_id: 'AKIA5test',
        secret_configured: true,
        region_id: 'ap-northeast-1',
        instance_id: 'tokyo-1',
        max_traffic: 0,
        schedule_enabled: false,
        start_time: '08:00',
        stop_time: '23:30',
        remark: '光帆东京节点',
        site_type: 'international',
      },
    ],
  }
  const mixedStatus = {
    system_last_run: new Date().toISOString(),
    accounts: [
      {
        id: 1,
        provider: 'aliyun_cdt',
        account: 'LTAI5t***',
        remark: '香港测试节点',
        region: 'cn-hongkong',
        region_name: '中国香港',
        flow_total: 200,
        flow_used: 190,
        percentage: 95,
        threshold: 95,
        over_threshold: true,
        instance_status: 'Running',
        last_updated: new Date().toISOString(),
        stale: false,
        schedule_enabled: false,
      },
      {
        ...lightsailSummary,
        flow_total: 0,
        flow_used: 120,
        over_threshold: true,
        stale: true,
        extension_disabled: true,
      },
    ],
  }
  const refreshedIDs: number[] = []
  await page.route('**/api/v1/system/init-status', (route) => route.fulfill({ json: { initialized: true } }))
  await page.route('**/api/v1/status', (route) => route.fulfill({ json: mixedStatus }))
  await page.route('**/api/v1/config', (route) => {
    if (route.request().method() === 'PUT') return route.fulfill({ json: { ok: true } })
    return route.fulfill({ json: mixedConfig })
  })
  await page.route('**/api/v1/accounts/*/refresh', (route) => {
    const matched = /\/accounts\/(\d+)\/refresh/.exec(route.request().url())
    if (matched) refreshedIDs.push(Number(matched[1]))
    return route.fulfill({ json: { id: 'job-1', status: 'queued' } })
  })
  await page.route('**/api/v1/extensions', (route) => route.fulfill({
    json: {
      extensions: [
        { id: 'terminal', name: '在线终端', description: 'Web SSH 终端', version: '1.0.0', category: 'ops', enabled: true },
        { id: 'aws_lightsail', name: 'AWS 光帆', description: 'AWS Lightsail', version: '1.0.0', category: 'provider', has_settings: false, enabled: false },
      ],
    },
  }))
  await page.route('**/api/v1/providers', (route) => route.fulfill({ json: { providers: providersWithDisabledLightsail } }))

  await page.setViewportSize({ width: 1440, height: 1000 })
  await page.goto('/')

  // 顶栏统计：实例总数保留 2，但运行中/告警/累计流量排除已停用的光帆账号。
  await expect(page.locator('.metric', { hasText: '实例总数' }).locator('strong')).toContainText('2')
  await expect(page.locator('.metric', { hasText: '运行中' }).locator('strong')).toContainText('1')
  await expect(page.locator('.metric', { hasText: '累计流量' }).locator('strong')).toContainText('190.0')
  await expect(page.locator('.metric', { hasText: '阈值告警' }).locator('strong')).toContainText('1')
  await expect(page.locator('.section-heading')).toContainText('2 个配置 · 1 个已停用')

  // 已停用光帆卡片：仍显示 AWS 光帆（非阿里云），且位于 区域 → IP 之后、扩展已停用 之前；待识别额度不显示 0 GB。
  const lsCard = page.locator('.account-card', { hasText: '光帆东京节点' })
  await expect(lsCard.locator('.provider-chip')).toHaveText('AWS 光帆')
  const lsMetaClasses = await lsCard.locator('.account-title__meta > *').evaluateAll((els) => els.map((el) => el.className))
  expect(lsMetaClasses).toEqual(['account-region', 'account-ip-button', 'provider-chip', 'ext-disabled-chip', 'ext-disabled-popover'])
  await expect(lsCard).not.toContainText('阿里云 CDT')
  await expect(lsCard).toContainText('/ 待识别')
  await expect(lsCard).not.toContainText('/ 0 GB')

  // 紧凑停用徽章与长警告弹窗。
  const badge = lsCard.getByRole('button', { name: '扩展已停用' })
  await expect(badge).toBeVisible()
  await expectNoHorizontalOverflow(page)
  await page.screenshot({ path: testInfo.outputPath('disabled-lightsail-desktop.png'), fullPage: true })
  await badge.click()
  const tip = lsCard.locator('.ext-disabled-popover')
  await expect(tip).toBeVisible()
  await expect(tip).toContainText('超限自动停机保护已停止')
  await expect(tip).toContainText('超额流量计费')
  await page.screenshot({ path: testInfo.outputPath('disabled-lightsail-popover.png'), fullPage: true })
  await page.keyboard.press('Escape')

  // 禁用刷新/启停/换 IP/终端按钮，实例设置仍可用。
  await expect(lsCard.getByRole('button', { name: '刷新实例' })).toBeDisabled()
  await expect(lsCard.getByRole('button', { name: '更换公网 IP' })).toBeDisabled()
  await expect(lsCard.getByRole('button', { name: '关机' })).toBeDisabled()
  await expect(lsCard.getByRole('button', { name: '在线终端' })).toBeDisabled()
  await expect(lsCard.getByRole('button', { name: '实例设置' })).toBeEnabled()

  // 阿里云卡片一律不显示厂商徽章，动作仍正常启用。
  const aliCard = page.locator('.account-card', { hasText: '香港测试节点' })
  await expect(aliCard.locator('.provider-chip')).toHaveCount(0)
  await expect(aliCard.getByRole('button', { name: '刷新实例' })).toBeEnabled()
  await expect(aliCard.getByRole('button', { name: '关机' })).toBeEnabled()
  await expect(aliCard.getByRole('button', { name: '在线终端' })).toBeEnabled()

  await page.setViewportSize({ width: 390, height: 844 })
  await expectNoHorizontalOverflow(page)
  await page.screenshot({ path: testInfo.outputPath('disabled-lightsail-mobile.png'), fullPage: true })
  await page.setViewportSize({ width: 1440, height: 1000 })

  // 编辑页：光帆厂商下拉只读保留当前值（非空白、非阿里云），复制禁用、删除可用；
  // 阿里云编辑表单与新增表单隐藏整个「云厂商」表单项。
  await page.getByRole('button', { name: '设置', exact: true }).click()
  await page.getByRole('button', { name: '实例', exact: true }).click()
  const lsEditor = page.locator('.account-editor', { hasText: '光帆东京节点' })
  await expect(lsEditor.getByText('云厂商', { exact: true })).toBeVisible()
  const providerSelect = lsEditor.locator('[role="combobox"]').first()
  await expect(providerSelect).toBeDisabled()
  await expect(providerSelect).toContainText('AWS 光帆（扩展已停用）')
  await expect(lsEditor.getByRole('button', { name: '复制' })).toBeDisabled()
  await expect(lsEditor.getByRole('button', { name: '删除' })).toBeEnabled()

  const aliEditor = page.locator('.account-editor', { hasText: '香港测试节点' })
  await expect(aliEditor.locator('.account-fields')).toHaveAttribute('data-provider', 'aliyun_cdt')
  await expect(aliEditor.getByText('云厂商', { exact: true })).toHaveCount(0)
  await expect(aliEditor.getByRole('button', { name: '复制' })).toBeEnabled()

  // 开启全局账单并保存：仅刷新支持账单且未停用的阿里云账号，跳过已停用光帆。
  await page.getByRole('button', { name: '系统', exact: true }).click()
  await page.locator('.toggle-row', { hasText: '账单与余额' }).click()
  await page.getByRole('button', { name: '保存更改' }).click()
  await expect.poll(() => refreshedIDs).toEqual([1])
})

test('meta badge ordering places lightsail chip after DDNS and before static IP and disabled chips', async ({ page }, testInfo) => {
  await page.route('**/api/v1/system/init-status', (route) => route.fulfill({ json: { initialized: true } }))
  await page.route('**/api/v1/config', (route) => route.fulfill({ json: { ...config, enable_billing: false } }))
  await page.route('**/api/v1/extensions', (route) => route.fulfill({
    json: {
      extensions: [
        { id: 'ddns', name: 'DDNS', description: 'DDNS', version: '1.0.0', category: 'network', enabled: true },
        { id: 'aws_lightsail', name: 'AWS 光帆', description: 'AWS Lightsail', version: '1.0.0', category: 'provider', has_settings: false, enabled: false },
      ],
    },
  }))
  await page.route('**/api/v1/extensions/ddns/membership', (route) => route.fulfill({
    json: {
      membership: {
        '1': { record_id: 1, name: 'hk.example.com', color: '#3b82f6' },
        '2': { record_id: 2, name: 'tokyo.example.com', color: '#10b981' },
      },
    },
  }))
  await page.route('**/api/v1/providers', (route) => route.fulfill({ json: { providers: providersWithDisabledLightsail } }))
  await page.route('**/api/v1/status', (route) => route.fulfill({
    json: {
      system_last_run: new Date().toISOString(),
      accounts: [
        {
          id: 1,
          provider: 'aliyun_cdt',
          account: 'LTAI5t***',
          remark: '香港测试节点',
          region: 'cn-hongkong',
          region_name: '中国香港',
          flow_total: 200,
          flow_used: 10,
          percentage: 5,
          threshold: 95,
          over_threshold: false,
          instance_status: 'Running',
          last_updated: new Date().toISOString(),
          stale: false,
          schedule_enabled: false,
        },
        {
          ...lightsailSummary,
          static_ip: true,
          extension_disabled: true,
        },
      ],
    },
  }))

  await page.setViewportSize({ width: 1440, height: 1000 })
  await page.goto('/')

  const aliCard = page.locator('.account-card', { hasText: '香港测试节点' })
  const lsCard = page.locator('.account-card', { hasText: '光帆东京节点' })
  await expect(aliCard.locator('.account-ddns-button')).toBeVisible()
  await expect(lsCard.locator('.account-ddns-button')).toBeVisible()

  const aliMeta = await aliCard.locator('.account-title__meta > *').evaluateAll((els) => els.map((el) => el.className))
  expect(aliMeta).toEqual(['account-region', 'account-ip-button', 'account-ddns-button'])

  const lsMeta = await lsCard.locator('.account-title__meta > *').evaluateAll((els) => els.map((el) => el.className))
  expect(lsMeta).toEqual([
    'account-region',
    'account-ip-button',
    'account-ddns-button',
    'provider-chip',
    'static-ip-chip',
    'ext-disabled-chip',
    'ext-disabled-popover',
  ])
  await page.screenshot({ path: testInfo.outputPath('meta-badge-order.png'), fullPage: true })
})
