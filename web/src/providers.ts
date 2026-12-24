import type { SelectOption } from './controls'
import type { ProviderCapabilities, ProviderMeta, ProviderRegion } from './types'

/** 默认厂商元数据（初始化首帧渲染及离线静态预览时使用，与后端 /api/v1/providers 同构）。 */
export const defaultProviders: ProviderMeta[] = [
  {
    id: 'aliyun_cdt',
    name: '阿里云 CDT',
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
  {
    id: 'aws_lightsail',
    name: 'AWS 光帆',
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
      ['us-east-1', '美东 · 弗吉尼亚 (us-east-1)'], ['us-east-2', '美东 · 俄亥俄 (us-east-2)'],
      ['us-west-2', '美西 · 俄勒冈 (us-west-2)'], ['ca-central-1', '加拿大 · 蒙特利尔 (ca-central-1)'],
      ['eu-west-1', '欧洲 · 爱尔兰 (eu-west-1)'], ['eu-west-2', '欧洲 · 伦敦 (eu-west-2)'],
      ['eu-west-3', '欧洲 · 巴黎 (eu-west-3)'], ['eu-central-1', '欧洲 · 法兰克福 (eu-central-1)'],
      ['eu-south-2', '欧洲 · 西班牙 (eu-south-2)'], ['eu-north-1', '欧洲 · 斯德哥尔摩 (eu-north-1)'],
      ['ap-northeast-1', '亚太 · 东京 (ap-northeast-1)'], ['ap-northeast-2', '亚太 · 首尔 (ap-northeast-2)'],
      ['ap-southeast-1', '亚太 · 新加坡 (ap-southeast-1)'], ['ap-southeast-2', '亚太 · 悉尼 · 半额度 (ap-southeast-2)'],
      ['ap-southeast-3', '亚太 · 雅加达 · 半额度 (ap-southeast-3)'], ['ap-southeast-5', '亚太 · 马来西亚 · 半额度 (ap-southeast-5)'],
      ['ap-south-1', '亚太 · 孟买 · 半额度 (ap-south-1)'], ['ap-east-1', '亚太 · 香港 · 半额度 (ap-east-1)'],
      ['sa-east-1', '南美 · 圣保罗 · 半额度 (sa-east-1)'],
    ].map(([value, label]) => ({ value, label })),
    instance_label: '实例名称',
    instance_placeholder: 'web-1',
    site_type_enabled: false,
    shutdown_mode_enabled: false,
    quota_mode: 'auto',
  },
]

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

/** 厂商下拉选项。 */
export function providerOptions(providers: ProviderMeta[]): SelectOption[] {
  return providers.map((item) => ({ value: item.id, label: item.name, meta: item.id }))
}

/** 是否任一已配置账号支持某能力（全局开关用）。 */
export function anyAccountSupports(providers: ProviderMeta[], accounts: { provider?: string }[], pick: (caps: ProviderCapabilities) => boolean): boolean {
  return accounts.some((account) => pick(capabilitiesOf(providers, account.provider)))
}
