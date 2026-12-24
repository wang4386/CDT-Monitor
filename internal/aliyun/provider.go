package aliyun

import (
	"context"
	"time"

	"github.com/wang4386/CDT-Monitor/internal/domain"
	"github.com/wang4386/CDT-Monitor/internal/provider"
)

// 编译期断言：*Client 满足中立的 provider.Client 接口。
var _ provider.Client = (*Client)(nil)

func (c *Client) ID() string { return domain.ProviderAliyunCDT }

// GetUsage 读取 CDT 本账期用量。
func (c *Client) GetUsage(ctx context.Context, account domain.Account, secret string, _ provider.UsageOptions) (domain.UsageReading, error) {
	value, at, err := c.GetTrafficAt(ctx, account, secret)
	if err != nil {
		return domain.UsageReading{}, err
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	return domain.UsageReading{UsedGB: value, InGB: 0, OutGB: value, At: at}, nil
}

// RotateIP 换 IP：阿里云不支持（能力位为假），必须在发起任何请求前返回 ErrUnsupported。
func (c *Client) RotateIP(context.Context, domain.Account, string) (domain.RotatedIP, error) {
	return domain.RotatedIP{}, provider.ErrUnsupported
}
