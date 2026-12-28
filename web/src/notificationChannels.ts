import type { Config } from './types'
import { defaultConfig } from './types'

export type NotificationsConfig = Config['notifications']
export type NotificationChannelId = keyof NotificationsConfig
export type LegacyMigrationChannelId = 'bark' | 'dingtalk' | 'wecom' | 'wxpusher'
export type NotificationChannelGroupId = 'messaging' | 'push' | 'bot' | 'custom'
export type NotificationStatusTone = 'ready' | 'incomplete' | 'disabled'

export type NotificationChannelGroup = {
  id: NotificationChannelGroupId
  label?: string
  dividerBefore?: boolean
}

export type NotificationChannelMeta = {
  id: NotificationChannelId
  group: NotificationChannelGroupId
  label: string
  description: string
  isEnabled: (notifications: Partial<NotificationsConfig>) => boolean
  missing: (notifications: Partial<NotificationsConfig>) => string[]
  testAcceptedHint: string
}

export type NotificationChannelStatus = {
  tone: NotificationStatusTone
  label: '已启用' | '缺配置' | '已配置' | '未启用'
  isEnabled: boolean
  isConfigured: boolean
  missing: string[]
}

export const NOTIFICATION_CHANNEL_GROUPS: readonly NotificationChannelGroup[] = [
  { id: 'messaging', label: '常用通讯' },
  { id: 'push', label: '推送服务' },
  { id: 'bot', label: '群机器人' },
  { id: 'custom', dividerBefore: true },
]

export function parseWxPusherUIDs(raw?: string): string[] {
  if (!raw) return []
  const seen = new Set<string>()
  const uids: string[] = []
  for (const part of raw.split(/[\r\n,，]+/)) {
    const uid = part.trim()
    if (!uid || seen.has(uid)) continue
    seen.add(uid)
    uids.push(uid)
  }
  return uids
}

export function isValidWxPusherUID(uid: string): boolean {
  return /^UID_[A-Za-z0-9_-]+$/.test(uid)
}

function isWxPusherAppReady(wx?: NotificationsConfig['wxpusher']): boolean {
  if (!wx?.enabled || wx.mode !== 'app') return false
  const hasToken = Boolean(wx.app_token?.trim() || wx.app_token_configured)
  const uids = parseWxPusherUIDs(wx.uids)
  return hasToken && uids.length > 0 && uids.every(isValidWxPusherUID)
}

export function normalizeNotifications(raw?: Partial<NotificationsConfig>): NotificationsConfig {
  const defaults = defaultConfig().notifications
  const rawWx = raw?.wxpusher
  return {
    email: { ...defaults.email, ...raw?.email },
    telegram: { ...defaults.telegram, ...raw?.telegram },
    gotify: { ...defaults.gotify, ...raw?.gotify },
    bark: { ...defaults.bark, ...raw?.bark },
    wxpusher: {
      ...defaults.wxpusher,
      ...rawWx,
      mode: rawWx?.mode === 'app' ? 'app' : 'spt',
      uids: rawWx?.uids ?? '',
    },
    dingtalk: { ...defaults.dingtalk, ...raw?.dingtalk },
    wecom: { ...defaults.wecom, ...raw?.wecom },
    webhook: { ...defaults.webhook, ...raw?.webhook },
  }
}

export const NOTIFICATION_CHANNELS: readonly NotificationChannelMeta[] = [
  {
    id: 'email',
    group: 'messaging',
    label: 'Email',
    description: '通过 SMTP 服务器发送告警与日报邮件',
    isEnabled: (n) => Boolean(n.email?.enabled),
    missing: (n) => {
      const items: string[] = []
      if (!n.email?.to?.trim()) items.push('接收邮箱')
      if (!n.email?.host?.trim()) items.push('SMTP Host')
      return items
    },
    testAcceptedHint: '测试通知已送达',
  },
  {
    id: 'telegram',
    group: 'messaging',
    label: 'Telegram',
    description: '通过 Bot API 向指定会话推送消息',
    isEnabled: (n) => Boolean(n.telegram?.enabled),
    missing: (n) => {
      const items: string[] = []
      if (!n.telegram?.token?.trim() && !n.telegram?.token_configured) items.push('Bot Token')
      if (!n.telegram?.chat_id?.trim()) items.push('Chat ID')
      return items
    },
    testAcceptedHint: '测试通知已送达',
  },
  {
    id: 'gotify',
    group: 'push',
    label: 'Gotify',
    description: '自建消息推送服务，支持内网 HTTP 与优先级',
    isEnabled: (n) => Boolean(n.gotify?.enabled),
    missing: (n) => {
      const items: string[] = []
      if (!n.gotify?.server_url?.trim()) items.push('服务器地址')
      if (!n.gotify?.token?.trim() && !n.gotify?.token_configured) items.push('应用令牌')
      return items
    },
    testAcceptedHint: 'Gotify 已受理，请在客户端核对收件',
  },
  {
    id: 'bark',
    group: 'push',
    label: 'Bark',
    description: 'iOS 推送服务，支持自托管与通知级别',
    isEnabled: (n) => Boolean(n.bark?.enabled),
    missing: (n) => {
      const items: string[] = []
      if (!n.bark?.device_key?.trim() && !n.bark?.device_key_configured) items.push('Device Key')
      return items
    },
    testAcceptedHint: 'Bark 已受理，请在客户端核对收件',
  },
  {
    id: 'wxpusher',
    group: 'push',
    label: 'WxPusher',
    description: '支持个人 SPT 推送与应用推送（AppToken + UID）',
    isEnabled: (n) => Boolean(n.wxpusher?.enabled),
    missing: (n) => {
      const items: string[] = []
      if (n.wxpusher?.mode === 'app') {
        if (!n.wxpusher.app_token?.trim() && !n.wxpusher.app_token_configured) items.push('App Token')
        const uids = parseWxPusherUIDs(n.wxpusher.uids)
        if (uids.length === 0) items.push('UID 列表')
        else if (uids.some((uid) => !isValidWxPusherUID(uid))) items.push('有效 UID（UID_ 开头）')
      } else if (!n.wxpusher?.spt?.trim() && !n.wxpusher?.spt_configured) {
        items.push('SPT')
      }
      return items
    },
    testAcceptedHint: 'WxPusher 已受理，请在客户端核对收件',
  },
  {
    id: 'dingtalk',
    group: 'bot',
    label: '钉钉',
    description: '钉钉群自定义机器人，支持加签校验',
    isEnabled: (n) => Boolean(n.dingtalk?.enabled),
    missing: (n) => {
      const items: string[] = []
      if (!n.dingtalk?.access_token?.trim() && !n.dingtalk?.access_token_configured) items.push('Access Token')
      return items
    },
    testAcceptedHint: '钉钉已受理，请在群聊核对收件',
  },
  {
    id: 'wecom',
    group: 'bot',
    label: '企业微信',
    description: '企业微信群机器人文本推送',
    isEnabled: (n) => Boolean(n.wecom?.enabled),
    missing: (n) => {
      const items: string[] = []
      if (!n.wecom?.key?.trim() && !n.wecom?.key_configured) items.push('Webhook Key')
      return items
    },
    testAcceptedHint: '企业微信已受理，请在群聊核对收件',
  },
  {
    id: 'webhook',
    group: 'custom',
    label: 'Webhook',
    description: '自定义 HTTP 请求',
    isEnabled: (n) => Boolean(n.webhook?.enabled),
    missing: (n) => {
      const items: string[] = []
      if (!n.webhook?.url?.trim()) items.push('URL')
      return items
    },
    testAcceptedHint: '测试通知已送达',
  },
]

export function getNotificationChannelMeta(id: NotificationChannelId): NotificationChannelMeta {
  return NOTIFICATION_CHANNELS.find((channel) => channel.id === id) ?? NOTIFICATION_CHANNELS[0]
}

export function getNotificationChannelStatus(
  meta: NotificationChannelMeta,
  notifications: Partial<NotificationsConfig>,
): NotificationChannelStatus {
  const isEnabled = meta.isEnabled(notifications)
  const missing = meta.missing(notifications)
  const isConfigured = missing.length === 0
  if (isEnabled && isConfigured) {
    return { tone: 'ready', label: '已启用', isEnabled, isConfigured, missing }
  }
  if (isEnabled && !isConfigured) {
    return { tone: 'incomplete', label: '缺配置', isEnabled, isConfigured, missing }
  }
  return {
    tone: 'disabled',
    label: isConfigured ? '已配置' : '未启用',
    isEnabled,
    isConfigured,
    missing,
  }
}

export function getVisibleNotificationGroups(
  channels: readonly NotificationChannelMeta[] = NOTIFICATION_CHANNELS,
): Array<{ group: NotificationChannelGroup; channels: NotificationChannelMeta[] }> {
  return NOTIFICATION_CHANNEL_GROUPS
    .map((group) => ({
      group,
      channels: channels.filter((channel) => channel.group === group.id),
    }))
    .filter((entry) => entry.channels.length > 0)
}

export function getNotificationSummary(notifications: Partial<NotificationsConfig>) {
  const readyChannels: NotificationChannelMeta[] = []
  let incompleteCount = 0
  for (const meta of NOTIFICATION_CHANNELS) {
    const status = getNotificationChannelStatus(meta, notifications)
    if (status.tone === 'ready') readyChannels.push(meta)
    else if (status.tone === 'incomplete') incompleteCount += 1
  }
  return {
    readyCount: readyChannels.length,
    incompleteCount,
    readyChannels,
  }
}

const VALID_BARK_LEVELS = new Set(['active', 'timeSensitive', 'passive'])
const TEMPLATE_TOKEN_SENTINEL = '__CDT_TEMPLATE_VAR__'
const TEMPLATE_TOKEN_PATTERN = /#[A-Z][A-Z0-9_]*#/g
const TEMPLATE_TOKEN_TEST_PATTERN = /#[A-Z][A-Z0-9_]*#/
const EXACT_TEMPLATE_TOKEN_PATTERN = /^#[A-Z][A-Z0-9_]*#$/

function safeDecodeURIComponent(value: string): string {
  try {
    return decodeURIComponent(value)
  } catch {
    return value
  }
}

function parseHttpUrl(raw: string, replaceTemplateTokens = false): URL | null {
  const trimmed = raw.trim()
  if (!trimmed) return null
  // Replace #TITLE# / #MSG# style template tokens before URL parsing so '#'
  // does not swallow trailing path segments or query parameters into hash.
  const candidate = replaceTemplateTokens ? trimmed.replace(TEMPLATE_TOKEN_PATTERN, TEMPLATE_TOKEN_SENTINEL) : trimmed
  try {
    const parsed = new URL(candidate)
    if (parsed.protocol !== 'http:' && parsed.protocol !== 'https:') return null
    return parsed
  } catch {
    return null
  }
}

function cleanQueryValue(value: string | null): string {
  const trimmed = (value ?? '').trim()
  if (!trimmed || trimmed.includes(TEMPLATE_TOKEN_SENTINEL) || EXACT_TEMPLATE_TOKEN_PATTERN.test(trimmed)) return ''
  return trimmed
}

export function detectLegacyWebhookMigration(
  notifications: Partial<NotificationsConfig>,
): LegacyMigrationChannelId | null {
  if (!notifications.webhook?.enabled) return null
  const provider = notifications.webhook.provider?.trim().toLowerCase()
  if (provider === 'wxpusher') {
    return isWxPusherAppReady(notifications.wxpusher) ? null : 'wxpusher'
  }
  if (provider !== 'bark' && provider !== 'dingtalk' && provider !== 'wecom') return null
  if (notifications[provider]?.enabled) return null
  return provider
}

export type LegacyWebhookParseResult =
  | { ok: true; channel: 'bark'; patch: Partial<NotificationsConfig['bark']> }
  | { ok: true; channel: 'dingtalk'; patch: Partial<NotificationsConfig['dingtalk']> }
  | { ok: true; channel: 'wecom'; patch: Partial<NotificationsConfig['wecom']> }
  | { ok: true; channel: 'wxpusher'; patch: Partial<NotificationsConfig['wxpusher']> }
  | { ok: false; channel: LegacyMigrationChannelId }

export function parseLegacyWebhookForChannel(
  channel: LegacyMigrationChannelId,
  webhook: NotificationsConfig['webhook'],
): LegacyWebhookParseResult {
  if (channel === 'bark') {
    const parsed = parseHttpUrl(webhook.url, true)
    if (!parsed) return { ok: false, channel }
    const segments = parsed.pathname.split('/').filter(Boolean)
    const tokenIndex = segments.findIndex((segment) => (
      segment.includes(TEMPLATE_TOKEN_SENTINEL) || TEMPLATE_TOKEN_TEST_PATTERN.test(safeDecodeURIComponent(segment))
    ))
    let baseSegments: string[] = []
    let rawKey = ''

    if (tokenIndex >= 1) {
      rawKey = segments[tokenIndex - 1]
      baseSegments = segments.slice(0, tokenIndex - 1)
    } else if (tokenIndex === -1) {
      const isOfficialHost = parsed.hostname.toLowerCase() === 'api.day.app'
      if (isOfficialHost && segments.length >= 1 && segments[0].toLowerCase() !== 'push') {
        rawKey = segments[0]
      } else if (segments.length === 1 && segments[0].toLowerCase() !== 'push') {
        rawKey = segments[0]
      } else if (segments.length === 2 && segments[1].toLowerCase() !== 'push') {
        baseSegments = [segments[0]]
        rawKey = segments[1]
      }
    }

    const deviceKey = safeDecodeURIComponent(rawKey).trim()
    if (!deviceKey || deviceKey.includes(TEMPLATE_TOKEN_SENTINEL) || deviceKey.toLowerCase() === 'push') {
      return { ok: false, channel }
    }
    const basePath = baseSegments.length > 0 ? `/${baseSegments.join('/')}` : ''
    const patch: Partial<NotificationsConfig['bark']> = {
      server_url: `${parsed.origin}${basePath}`,
      device_key: deviceKey,
    }
    const group = cleanQueryValue(parsed.searchParams.get('group'))
    const sound = cleanQueryValue(parsed.searchParams.get('sound'))
    const level = cleanQueryValue(parsed.searchParams.get('level'))
    if (group) patch.group = group
    if (sound) patch.sound = sound
    if (level && VALID_BARK_LEVELS.has(level)) patch.level = level
    return { ok: true, channel: 'bark', patch }
  }

  if (channel === 'dingtalk') {
    const parsed = parseHttpUrl(webhook.url)
    if (!parsed) return { ok: false, channel }
    const accessToken = cleanQueryValue(parsed.searchParams.get('access_token'))
    if (!accessToken) return { ok: false, channel }
    const patch: Partial<NotificationsConfig['dingtalk']> = { access_token: accessToken }
    const secret = webhook.secret?.trim()
    if (secret) patch.secret = secret
    return { ok: true, channel: 'dingtalk', patch }
  }

  if (channel === 'wxpusher') {
    const rawBody = webhook.body?.trim()
    if (!rawBody) return { ok: false, channel }
    let parsedBody: unknown
    try {
      parsedBody = JSON.parse(rawBody)
    } catch {
      return { ok: false, channel }
    }
    if (!parsedBody || typeof parsedBody !== 'object' || Array.isArray(parsedBody)) {
      return { ok: false, channel }
    }
    const record = parsedBody as Record<string, unknown>
    const appToken = typeof record.appToken === 'string' ? cleanQueryValue(record.appToken) : ''
    const extractedUIDs: string[] = []
    if (Array.isArray(record.uids)) {
      for (const item of record.uids) {
        if (typeof item !== 'string') continue
        const uid = cleanQueryValue(item)
        if (uid) extractedUIDs.push(uid)
      }
    }
    if (typeof record.uid === 'string') {
      const uid = cleanQueryValue(record.uid)
      if (uid) extractedUIDs.push(uid)
    }
    const uids = parseWxPusherUIDs(extractedUIDs.join('\n'))
    if (!appToken && uids.length === 0) {
      return { ok: false, channel }
    }
    const patch: Partial<NotificationsConfig['wxpusher']> = { mode: 'app' }
    if (appToken) patch.app_token = appToken
    if (uids.length > 0) patch.uids = uids.join('\n')
    return { ok: true, channel: 'wxpusher', patch }
  }

  const parsed = parseHttpUrl(webhook.url)
  if (!parsed) return { ok: false, channel }
  const key = cleanQueryValue(parsed.searchParams.get('key'))
  if (!key) return { ok: false, channel }
  return { ok: true, channel: 'wecom', patch: { key } }
}
