package probe

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Result represents a single endpoint reachability check.
type Result struct {
	Target     string    `json:"target"`
	Kind       string    `json:"kind"`
	Reachable  bool      `json:"reachable"`
	StatusCode int       `json:"status_code,omitempty"`
	LatencyMS  int64     `json:"latency_ms"`
	Message    string    `json:"message"`
	CheckedAt  time.Time `json:"checked_at"`
}

// CheckEndpoint tests either an HTTP(S) URL or a raw TCP host:port (or ws/wss/grpc URL).
func CheckEndpoint(ctx context.Context, rawTarget string) Result {
	target := strings.TrimSpace(rawTarget)
	res := Result{
		Target:    target,
		CheckedAt: time.Now(),
	}
	if target == "" {
		res.Message = "目标地址为空"
		return res
	}

	start := time.Now()
	if strings.HasPrefix(target, "http://") || strings.HasPrefix(target, "https://") {
		res.Kind = "http"
		client := &http.Client{
			Timeout: 6 * time.Second,
			Transport: &http.Transport{
				TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12},
			},
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		if err != nil {
			res.Message = "URL 无效: " + err.Error()
			return res
		}
		req.Header.Set("User-Agent", "lazycat-frp-manager/1.0")
		resp, err := client.Do(req)
		res.LatencyMS = time.Since(start).Milliseconds()
		if err != nil {
			res.Message = err.Error()
			return res
		}
		defer resp.Body.Close()
		res.StatusCode = resp.StatusCode
		res.Reachable = resp.StatusCode < 500
		if res.Reachable {
			res.Message = fmt.Sprintf("HTTP %d (%d ms)", resp.StatusCode, res.LatencyMS)
		} else {
			res.Message = fmt.Sprintf("服务端异常 HTTP %d (%d ms)", resp.StatusCode, res.LatencyMS)
		}
		return res
	}

	// Handle ws://, wss://, grpc://, grpcs:// or raw host:port via TCP dial.
	res.Kind = "tcp"
	hostPort := target
	if strings.Contains(target, "://") {
		u, err := url.Parse(target)
		if err != nil || u.Host == "" {
			res.Message = "地址解析失败"
			return res
		}
		hostPort = u.Host
		if u.Port() == "" {
			switch u.Scheme {
			case "wss", "grpcs", "https":
				hostPort = net.JoinHostPort(u.Hostname(), "443")
			case "ws", "grpc", "http":
				hostPort = net.JoinHostPort(u.Hostname(), "80")
			}
		}
	}

	dialer := &net.Dialer{Timeout: 5 * time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", hostPort)
	res.LatencyMS = time.Since(start).Milliseconds()
	if err != nil {
		res.Message = err.Error()
		return res
	}
	_ = conn.Close()
	res.Reachable = true
	res.Message = fmt.Sprintf("TCP 连通 (%d ms)", res.LatencyMS)
	return res
}
