package api

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"net/url"
	"strings"
)

// callbackSecret 允许单独设置 TM_CALLBACK_SECRET；没有设置时退回 API Key。
// 示例 Agent 使用同一个值验证签名。
func (s *Server) callbackSecret() string {
	if s.cfg.CallbackSecret != "" {
		return s.cfg.CallbackSecret
	}
	return s.cfg.APIKey
}

// signCallback 对 "<unix_seconds>.<raw_body>" 做 HMAC-SHA256。
// Header: X-TM-Signature: sha256=<hex>，X-TM-Timestamp: <unix_seconds>。
func signCallback(secret string, timestamp int64, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = fmt.Fprintf(mac, "%d.", timestamp)
	_, _ = mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// callbackAllowed 在创建 run 和真正回调前都调用，降低 SSRF 风险。
func (s *Server) callbackAllowed(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return false
	}

	// 1) 显式白名单优先
	if len(s.cfg.AllowCallbackHosts) > 0 {
		host := strings.ToLower(u.Hostname())
		for _, allowed := range s.cfg.AllowCallbackHosts {
			if strings.ToLower(strings.TrimSpace(allowed)) == host {
				return true
			}
		}
		return false
	}

	// 2) 本地开发放行私网（默认关闭）
	if s.cfg.AllowPrivateCallbacks {
		return true
	}

	// 3) 默认拒绝 loopback / 私网 / link-local / 0.0.0.0
	ips, err := net.LookupIP(u.Hostname())
	if err != nil {
		return false
	}
	for _, ip := range ips {
		if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() {
			return false
		}
	}
	return true
}
