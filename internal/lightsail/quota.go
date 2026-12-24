package lightsail

import "strings"

// bundleMonthlyGB 返回标准区域下某套餐的月度流量额度（GB，十进制口径）。
//
// 未知套餐返回 nil，绝不猜测，也不退回「看起来合理」的默认值 —— 猜错会让阈值形同虚设。
//
// 数据来源：AWS Lightsail 定价页的「Instance bundle」表。
// AWS 文档：Nano 1 TB / Micro 2 TB / Small 3 TB / Medium 4 TB /
// Large 5 TB / XLarge 6 TB / 2XLarge 7 TB。
func bundleMonthlyGB(bundleID string) *float64 {
	id := strings.ToLower(strings.TrimSpace(bundleID))
	var tb float64
	switch id {
	// Linux / Unix 套餐（含双栈 _1_0/_2_0/_3_0 与纯 IPv6 *_ipv6_3_0）
	case "nano_1_0", "nano_2_0", "nano_3_0", "nano_ipv6_3_0":
		tb = 1
	case "micro_1_0", "micro_2_0", "micro_3_0", "micro_ipv6_3_0":
		tb = 2
	case "small_1_0", "small_2_0", "small_3_0", "small_ipv6_3_0":
		tb = 3
	case "medium_1_0", "medium_2_0", "medium_3_0", "medium_ipv6_3_0":
		tb = 4
	case "large_1_0", "large_2_0", "large_3_0", "large_ipv6_3_0":
		tb = 5
	case "xlarge_1_0", "xlarge_2_0", "xlarge_3_0", "xlarge_ipv6_3_0":
		tb = 6
	case "2xlarge_1_0", "2xlarge_2_0", "2xlarge_3_0", "2xlarge_ipv6_3_0":
		tb = 7
	// Windows 套餐：流量额度与同级 Linux 相同，只是价格不同
	case "nano_win_1_0", "nano_win_2_0", "nano_win_3_0":
		tb = 1
	case "micro_win_1_0", "micro_win_2_0", "micro_win_3_0":
		tb = 2
	case "small_win_1_0", "small_win_2_0", "small_win_3_0":
		tb = 3
	case "medium_win_1_0", "medium_win_2_0", "medium_win_3_0":
		tb = 4
	case "large_win_1_0", "large_win_2_0", "large_win_3_0":
		tb = 5
	case "xlarge_win_1_0", "xlarge_win_2_0", "xlarge_win_3_0":
		tb = 6
	case "2xlarge_win_1_0", "2xlarge_win_2_0", "2xlarge_win_3_0":
		tb = 7
	default:
		return nil
	}
	// AWS Lightsail API 的 gbPerMonthAllocated 按 1 TB = 1024 GB 返回（如 0.5 TB = 512 GB）。
	gb := tb * 1024.0
	return &gb
}

// halfAllowanceRegion 该区域是否为「半额度」区域（套餐流量与其他区域相比减半）。
//
// AWS 把亚太的孟买、悉尼、雅加达、马来西亚、香港，以及南美的圣保罗
// 单列一档：同 bundleId 的实例流量额度只有标准区域的一半。
func halfAllowanceRegion(region string) bool {
	switch strings.ToLower(strings.TrimSpace(region)) {
	case "ap-south-1", "ap-southeast-2", "ap-southeast-3", "ap-southeast-5", "ap-east-1", "sa-east-1":
		return true
	}
	return false
}

// bundleMonthlyGBForRegion 返回某套餐在某区域的月度流量额度（GB）。
// 未知套餐返回 nil。
func bundleMonthlyGBForRegion(bundleID, region string) *float64 {
	gb := bundleMonthlyGB(bundleID)
	if gb == nil {
		return nil
	}
	value := *gb
	if halfAllowanceRegion(region) {
		value /= 2
	}
	return &value
}
