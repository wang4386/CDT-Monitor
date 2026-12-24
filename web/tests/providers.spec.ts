import { expect, test } from '@playwright/test'
import { defaultProviders } from '../src/providers'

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
  await page.route('**/api/v1/providers', (route) => route.fulfill({ json: { providers: defaultProviders } }))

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
  // 厂商标识 + 时间口径标签。
  await expect(card.getByText('AWS 光帆')).toBeVisible()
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

test('settings account editor switches provider and hides unsupported fields', async ({ page }, testInfo) => {
  await page.route('**/api/v1/system/init-status', (route) => route.fulfill({ json: { initialized: true } }))
  await page.route('**/api/v1/status', (route) => route.fulfill({ json: { accounts: [], system_last_run: new Date().toISOString() } }))
  await page.route('**/api/v1/config', (route) => route.fulfill({ json: config }))
  await page.route('**/api/v1/extensions', (route) => route.fulfill({ json: { extensions: [] } }))
  await page.route('**/api/v1/providers', (route) => route.fulfill({ json: { providers: defaultProviders } }))

  await page.setViewportSize({ width: 1440, height: 1000 })
  await page.goto('/')
  await page.getByRole('button', { name: '设置', exact: true }).click()
  await page.getByRole('button', { name: '实例', exact: true }).click()

  const editor = page.locator('.account-editor').first()
  await expect(editor).toBeVisible()
  // 默认阿里云：实例 ID 标签与定时编排都在。
  await expect(editor.getByText('实例 ID')).toBeVisible()
  await expect(editor.locator('.schedule-orchestrator')).toHaveCount(1)

  // 切到 AWS 光帆：标签变「实例名称」、地域列表换成 AWS 区域、定时编排消失。
  await editor.locator('select, [role="combobox"]').first().click()
  await page.getByRole('option', { name: /AWS 光帆/ }).click()
  await expect(editor.getByText('实例名称')).toBeVisible()
  await expect(editor.locator('.schedule-orchestrator')).toHaveCount(0)
  await expect(editor.getByText('不支持定时开关机')).toBeVisible()
  // 站点类型对光帆无意义，隐藏。
  await expect(editor.getByText('站点类型')).toHaveCount(0)
  // 流量额度变为可留空的自动识别。
  await expect(editor.getByText('流量额度（自动识别）')).toBeVisible()
  await expect(editor.getByText('流量额度（手动覆盖）')).toHaveCount(0)
  await page.screenshot({ path: testInfo.outputPath('provider-switch.png'), fullPage: true })

  // 切回阿里云：手动模式额度恢复默认 200（不能停在 0）。
  await editor.locator('select, [role="combobox"]').first().click()
  await page.getByRole('option', { name: /阿里云 CDT/ }).click()
  await expect(editor.locator('input[type="number"]').first()).toHaveValue('200')
})

test('provider capability gates hold in setup wizard, general settings, and aliyun modal', async ({ page }) => {
  // 1) 安装向导紧凑模式切到光帆时，不应泄漏日报推送选项。
  await page.route('**/api/v1/system/init-status', (route) => route.fulfill({ json: { initialized: false } }))
  await page.route('**/api/v1/providers', (route) => route.fulfill({ json: { providers: defaultProviders } }))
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
  await page.route('**/api/v1/providers', (route) => route.fulfill({ json: { providers: defaultProviders } }))

  await page.goto('/')
  await page.getByRole('button', { name: '实例设置' }).click()
  const modal = page.locator('.instance-settings-modal')
  await expect(modal.locator('.public-ip-context')).toHaveText('阿里云 CDT')
  await modal.getByRole('button', { name: '关闭', exact: true }).click()

  await page.getByRole('button', { name: '设置', exact: true }).click()
  await expect(page.getByText('停机模式', { exact: true })).toHaveCount(0)
})
