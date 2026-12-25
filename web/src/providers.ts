import type { SelectOption } from './controls'
import type { ProviderCapabilities, ProviderMeta, ProviderRegion } from './types'

/** 默认厂商元数据（仅保留默认启用的阿里云 CDT，避免接口失败时泄漏可选扩展厂商）。 */
export const defaultProviders: ProviderMeta[] = [
  {
    id: 'aliyun_cdt',
    name: '阿里云 CDT',
    enabled: true,
    capabilities: {
      traffic_monitor: true,
      quota_scope: 'account',
      balance_query: true,
      instance_power: true,
      scheduled_power: true,
      spot_keep_alive: true,
      threshold_stop: true,
      dns_linkage: true,
      usage_split_in_out: false,
      ip_rotate: false,
      period_label: '北京时间账期',
      quota_unit: 'GB',
    },
    credentials: [
      { key: 'access_key_id', label: 'AccessKey ID', secret: false, placeholder: 'LTAI5t…' },
      { key: 'access_key_secret', label: 'AccessKey Secret', secret: true, placeholder: '输入 Secret' },
    ],
    regions: [
      ['cn-hongkong', '中国香港'], ['cn-hangzhou', '华东 1（杭州）'], ['cn-shanghai', '华东 2（上海）'],
      ['cn-qingdao', '华北 1（青岛）'], ['cn-beijing', '华北 2（北京）'], ['cn-zhangjiakou', '华北 3（张家口）'],
      ['cn-huhehaote', '华北 5（呼和浩特）'], ['cn-wulanchabu', '华北 6（乌兰察布）'], ['cn-shenzhen', '华南 1（深圳）'],
      ['cn-heyuan', '华南 2（河源）'], ['cn-guangzhou', '华南 3（广州）'], ['cn-chengdu', '西南 1（成都）'],
      ['ap-southeast-1', '新加坡'], ['ap-northeast-1', '日本（东京）'], ['ap-northeast-2', '韩国（首尔）'],
      ['us-west-1', '美国（硅谷）'], ['us-east-1', '美国（弗吉尼亚）'],
    ].map(([value, label]) => ({ value, label })),
    instance_label: '实例 ID',
    instance_placeholder: 'i-bp…',
    site_type_enabled: true,
    shutdown_mode_enabled: true,
    quota_mode: 'manual',
  },
]

export const LIGHTSAIL_PROVIDER_ID = 'aws_lightsail'

/** 判断 AWS 光帆扩展是否开启（仅条目存在且 enabled === true 才算开启；缺失或 false 均视为关闭）。 */
export function isLightsailEnabled(providers: ProviderMeta[]): boolean {
  return providers.some((item) => item.id === LIGHTSAIL_PROVIDER_ID && item.enabled === true)
}

export function isProviderDisabled(providers: ProviderMeta[], id?: string): boolean {
  const wanted = (id || '').trim() || 'aliyun_cdt'
  if (wanted === LIGHTSAIL_PROVIDER_ID) return !isLightsailEnabled(providers)
  const found = providers.find((item) => item.id === wanted)
  return found ? found.enabled === false : wanted !== 'aliyun_cdt'
}

export function providerMetaOf(providers: ProviderMeta[], id?: string): ProviderMeta {
  const wanted = (id || '').trim() || 'aliyun_cdt'
  const found = providers.find((item) => item.id === wanted)
  if (found) return found
  return providers[0] || defaultProviders[0]
}

/** 从账号 DTO 或元数据表读取厂商能力矩阵。 */
export function capabilitiesOf(providers: ProviderMeta[], providerId?: string, capabilities?: ProviderCapabilities): ProviderCapabilities {
  if (capabilities) return capabilities
  return providerMetaOf(providers, providerId).capabilities
}

/** 厂商地域下拉选项（含地域代码作为 meta 便于搜索）。 */
export function regionOptions(meta: ProviderMeta): SelectOption[] {
  return meta.regions.map((region: ProviderRegion) => ({ value: region.value, label: region.label, meta: region.value }))
}

/** 厂商下拉选项（过滤已停用扩展厂商）。 */
export function providerOptions(providers: ProviderMeta[]): SelectOption[] {
  return providers
    .filter((item) => (item.id === LIGHTSAIL_PROVIDER_ID ? item.enabled === true : item.enabled !== false))
    .map((item) => ({ value: item.id, label: item.name, meta: item.id }))
}

/** 是否任一已配置账号支持某能力（全局开关用）。 */
export function anyAccountSupports(providers: ProviderMeta[], accounts: { provider?: string }[], pick: (caps: ProviderCapabilities) => boolean): boolean {
  return accounts.some((account) => pick(capabilitiesOf(providers, account.provider)))
}
