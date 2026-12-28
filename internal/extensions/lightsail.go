package extensions

import (
	"context"
	"net/http"

	"github.com/wang4386/CDT-Monitor/internal/domain"
)

// LightsailExtension 将 AWS 光帆作为默认关闭的内置扩展暴露在扩展管理页。
// 故意不实现 lifecycleAware：停用不得取消已在途的 rotateIP，避免停机后取消启动。
type LightsailExtension struct{}

func NewLightsailExtension() *LightsailExtension {
	return &LightsailExtension{}
}

func (e *LightsailExtension) Meta() Metadata {
	hasSettings := false
	return Metadata{
		ID:          domain.ProviderAWSLightsail,
		Name:        "AWS 光帆",
		Description: "启用 AWS Lightsail 实例流量监控、动态 IP 更换与超限自动停机；关闭后隐藏添加入口并停止轮询与超限停机保护，已有配置会保留。",
		Version:     "1.0.0",
		Category:    "provider",
		Permissions: []string{"AWS Lightsail API（查询实例与流量指标、开机 / 停机）"},
		HasSettings: &hasSettings,
	}
}

func (e *LightsailExtension) RegisterRoutes(*http.ServeMux, func(string, http.Handler) http.Handler, func(context.Context) bool) {
}

func (e *LightsailExtension) Tick(context.Context) error {
	return nil
}
