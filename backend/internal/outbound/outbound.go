package outbound

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"yingce/backend/internal/kernel"

	"golang.org/x/net/http/httpproxy"
	"golang.org/x/net/proxy"
)

const (
	maxOutboundRedirects     = 5
	maxOutboundHeaderCount   = 32
	maxOutboundHeaderBytes   = 16 << 10
	maxProxyURLBytes         = 512
	outboundDNSLookupTimeout = 5 * time.Second
	happyEyeballsFallback    = 300 * time.Millisecond
	CustomRelayHeadersHeader = "X-Canvas-Upstream-Headers"
	DefaultOutboundUserAgent = "CanvasViewport/1.0 (+https://github.com/ddcat-ai/open-ai-canvas)"
)

type OutboundHeader struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

var (
	outboundTransport                = newOutboundTransport(resolveOutboundHost, true)
	outboundStreamingTransport       = newOutboundStreamingTransport(resolveOutboundHost, true)
	outboundDirectTransport          = newOutboundTransport(resolveOutboundHost, false)
	outboundDirectStreamingTransport = newOutboundStreamingTransport(resolveOutboundHost, false)
	customRelayTransport             = newOutboundTransport(resolveCustomRelayHost, false)
	customRelayStreamingTransport    = newOutboundStreamingTransport(resolveCustomRelayHost, false)
	proxyTransportMu                 sync.Mutex
	envProxyMu                       sync.RWMutex
	cachedEnvProxyKey                string
	cachedEnvProxyFunc               func(*url.URL) (*url.URL, error)
	proxyTransportCache              = make(map[string]*http.Transport)
	proxyTransportOrder              []string
	maxProxyTransports               = 64
	blockedOutboundPrefixes          = []netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/8"),
		netip.MustParsePrefix("100.64.0.0/10"),
		netip.MustParsePrefix("240.0.0.0/4"),
		netip.MustParsePrefix("64:ff9b::/96"),
		netip.MustParsePrefix("64:ff9b:1::/48"),
		netip.MustParsePrefix("2001::/32"),
		netip.MustParsePrefix("2002::/16"),
	}
	blockedCustomRelayPrefixes = []netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/8"),
		netip.MustParsePrefix("100.64.0.0/10"),
		netip.MustParsePrefix("192.0.0.0/24"),
		netip.MustParsePrefix("192.0.2.0/24"),
		netip.MustParsePrefix("198.18.0.0/15"),
		netip.MustParsePrefix("198.51.100.0/24"),
		netip.MustParsePrefix("203.0.113.0/24"),
		netip.MustParsePrefix("240.0.0.0/4"),
		netip.MustParsePrefix("64:ff9b::/96"),
		netip.MustParsePrefix("64:ff9b:1::/48"),
		netip.MustParsePrefix("100::/64"),
		netip.MustParsePrefix("2001::/32"),
		netip.MustParsePrefix("2001:db8::/32"),
		netip.MustParsePrefix("2002::/16"),
	}
)

func ValidateOutboundURL(rawURL string) (*url.URL, error) {
	parsed, err := parseOutboundURL(rawURL)
	if err != nil {
		return nil, err
	}
	if err := ValidateOutboundHost(parsed.Hostname()); err != nil {
		return nil, err
	}
	return parsed, nil
}

// ValidateOutboundURLWithProxy 保留 URL 和字面 IP 的 SSRF 校验，但把域名解析交给
// 渠道代理。代理场景下后端本机可能没有目标域名的 DNS，或解析结果是 TUN fake-ip，
// 这两种情况都不能在请求发出前阻断远端代理解析。
func ValidateOutboundURLWithProxy(rawURL string, proxyURL string) (*url.URL, error) {
	if strings.TrimSpace(proxyURL) == "" {
		return ValidateOutboundURL(rawURL)
	}
	if _, err := ValidateProxyURL(proxyURL); err != nil {
		return nil, err
	}
	parsed, err := parseOutboundURL(rawURL)
	if err != nil {
		return nil, err
	}
	host := normalizeOutboundHost(parsed.Hostname())
	allowPrivateHost := allowPrivateUpstreams() || AllowedPrivateUpstreamHost(host)
	if !allowPrivateHost && (host == "localhost" || strings.HasSuffix(host, ".localhost")) {
		return nil, BadAuthRequest("不允许访问本机或内网地址")
	}
	if !allowPrivateHost && isSuspiciousNonCanonicalIPLiteral(host) {
		return nil, BadAuthRequest("不允许访问非标准格式 IP 或带区域标识的地址")
	}
	if ip := net.ParseIP(host); ip != nil && !allowPrivateHost && blockedOutboundIP(ip) {
		return nil, BadAuthRequest("不允许访问本机、内网或链路本地地址")
	}
	return parsed, nil
}

func isCNumericLiteral(part string) bool {
	if part == "" {
		return false
	}
	_, err := strconv.ParseUint(part, 0, 64)
	return err == nil
}

// isSuspiciousNonCanonicalIPLiteral catches IPv6 zone IDs (e.g. fe80::1%eth0) and
// non-canonical IPv4 literals (e.g. 127.1, 0177.0.0.1, 0xa9fea9fe, 2852039166) that
// net.ParseIP rejects as hostnames but downstream proxy resolvers interpret as IPs.
func isSuspiciousNonCanonicalIPLiteral(host string) bool {
	if host == "" {
		return false
	}
	if strings.Contains(host, "%") {
		return true
	}
	if net.ParseIP(host) != nil {
		return false
	}
	parts := strings.Split(host, ".")
	if len(parts) < 1 || len(parts) > 4 {
		return false
	}
	for _, part := range parts {
		if !isCNumericLiteral(part) {
			return false
		}
	}
	return true
}

func parseOutboundURL(rawURL string) (*url.URL, error) {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || parsed.Hostname() == "" {
		return nil, BadAuthRequest("外部服务地址无效")
	}
	if parsed.Scheme != "https" && parsed.Scheme != "http" {
		return nil, BadAuthRequest("外部服务地址只支持 http/https")
	}
	if parsed.User != nil {
		return nil, BadAuthRequest("外部服务地址不允许包含认证信息")
	}
	return parsed, nil
}

// 用户自定义渠道必须使用更严格的出口策略：不接受 URL 凭据，且仅部署者精确配置的
// 主机可以路由到私网或使用会明文传输 API Key 的 HTTP。
func ValidateCustomRelayURL(rawURL string) (*url.URL, error) {
	if len(strings.TrimSpace(rawURL)) > 4096 {
		return nil, BadAuthRequest("自定义渠道地址过长")
	}
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || parsed.Hostname() == "" || !parsed.IsAbs() {
		return nil, BadAuthRequest("自定义渠道地址无效")
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "https" && scheme != "http" {
		return nil, BadAuthRequest("自定义渠道地址只支持 http/https")
	}
	if scheme == "http" && !AllowedPrivateUpstreamHost(parsed.Hostname()) {
		return nil, BadAuthRequest("自定义渠道 HTTP 仅允许访问已配置的可信上游主机")
	}
	if parsed.User != nil {
		return nil, BadAuthRequest("自定义渠道地址不允许包含认证信息")
	}
	if parsed.Fragment != "" {
		return nil, BadAuthRequest("自定义渠道地址不允许包含片段")
	}
	host := normalizeOutboundHost(parsed.Hostname())
	if !AllowedPrivateUpstreamHost(host) && isSuspiciousNonCanonicalIPLiteral(host) {
		return nil, BadAuthRequest("不允许访问非标准格式 IP 或带区域标识的地址")
	}
	if err := validateCustomRelayHost(host); err != nil {
		return nil, err
	}
	return parsed, nil
}

// ValidateUserMediaURL 对用户提交的远程媒体下载/导入 URL 执行严格 SSRF 校验：
// 忽略全局 CANVAS_ALLOW_PRIVATE_UPSTREAMS 开关、禁用 URL 凭据与片段、拒绝非标准 IP 和保留网段，
// 仅放行 CANVAS_ALLOWED_PRIVATE_UPSTREAM_HOSTS 精确配置的主机。
func ValidateUserMediaURL(rawURL string) (*url.URL, error) {
	trimmed := strings.TrimSpace(rawURL)
	if len(trimmed) > 4096 {
		return nil, BadAuthRequest("外部媒体地址过长")
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Hostname() == "" || !parsed.IsAbs() {
		return nil, BadAuthRequest("外部媒体地址无效")
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "https" && scheme != "http" {
		return nil, BadAuthRequest("外部媒体地址只支持 http/https")
	}
	if parsed.User != nil {
		return nil, BadAuthRequest("外部媒体地址不允许包含认证信息")
	}
	if parsed.Fragment != "" {
		return nil, BadAuthRequest("外部媒体地址不允许包含片段")
	}
	host := normalizeOutboundHost(parsed.Hostname())
	if !AllowedPrivateUpstreamHost(host) && isSuspiciousNonCanonicalIPLiteral(host) {
		return nil, BadAuthRequest("不允许访问非标准格式 IP 或带区域标识的地址")
	}
	if err := validateCustomRelayHost(host); err != nil {
		return nil, err
	}
	return parsed, nil
}

// ValidateProxyURL 校验渠道级代理地址。代理可以使用认证信息和私网地址，
// 因为它是管理员配置的出口，而不是用户可控的上游 URL。
func ValidateProxyURL(rawURL string) (*url.URL, error) {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return nil, nil
	}
	if len(rawURL) > maxProxyURLBytes {
		return nil, BadAuthRequest("渠道代理地址过长")
	}
	parsed, err := url.Parse(rawURL)
	if err != nil || !parsed.IsAbs() || parsed.Hostname() == "" {
		return nil, BadAuthRequest("渠道代理地址无效")
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "socks5" && scheme != "socks5h" && scheme != "http" && scheme != "https" {
		return nil, BadAuthRequest("渠道代理只支持 socks5/socks5h/http/https")
	}
	if parsed.Fragment != "" {
		return nil, BadAuthRequest("渠道代理地址不允许包含片段")
	}
	return parsed, nil
}

func sameOrigin(left, right *url.URL) bool {
	if left == nil || right == nil {
		return false
	}
	return strings.EqualFold(left.Scheme, right.Scheme) && strings.EqualFold(left.Host, right.Host)
}

func stripSensitiveRedirectHeaders(req *http.Request, via []*http.Request) {
	if len(via) == 0 || sameOrigin(via[0].URL, req.URL) {
		return
	}
	for name := range req.Header {
		lower := strings.ToLower(name)
		if lower == "authorization" || lower == "proxy-authorization" || lower == "cookie" ||
			strings.Contains(lower, "key") || strings.Contains(lower, "token") ||
			strings.Contains(lower, "secret") || strings.Contains(lower, "auth") ||
			strings.Contains(lower, "sign") {
			req.Header.Del(name)
		}
	}
}

func OutboundHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Transport: outboundTransport,
		Timeout:   timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxOutboundRedirects {
				return errors.New("外部服务重定向次数过多")
			}
			stripSensitiveRedirectHeaders(req, via)
			_, err := ValidateOutboundURL(req.URL.String())
			return err
		},
	}
}

// OutboundStreamingHTTPClient 用于大文件流式下载（不设整请求 Timeout，但通过专用 Transport 的 30s ResponseHeaderTimeout 避免源站响应头卡死永久挂起）。
func OutboundStreamingHTTPClient() *http.Client {
	return &http.Client{
		Transport: outboundStreamingTransport,
		Timeout:   0,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxOutboundRedirects {
				return errors.New("外部服务重定向次数过多")
			}
			stripSensitiveRedirectHeaders(req, via)
			_, err := ValidateOutboundURL(req.URL.String())
			return err
		},
	}
}

// OutboundDirectHTTPClient disables environment HTTP(S)_PROXY so untrusted
// user-supplied URLs cannot bypass SSRF DNS/IP validation via an upstream proxy.
func OutboundDirectHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Transport: outboundDirectTransport,
		Timeout:   timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxOutboundRedirects {
				return errors.New("外部服务重定向次数过多")
			}
			stripSensitiveRedirectHeaders(req, via)
			_, err := ValidateOutboundURL(req.URL.String())
			return err
		},
	}
}

// OutboundDirectStreamingHTTPClient disables environment proxies for untrusted
// streaming downloads while keeping ResponseHeaderTimeout protection.
func OutboundDirectStreamingHTTPClient() *http.Client {
	return &http.Client{
		Transport: outboundDirectStreamingTransport,
		Timeout:   0,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxOutboundRedirects {
				return errors.New("外部服务重定向次数过多")
			}
			stripSensitiveRedirectHeaders(req, via)
			_, err := ValidateOutboundURL(req.URL.String())
			return err
		},
	}
}

// OutboundHTTPClientWithProxy 创建使用指定代理的出站客户端。
// proxyURL 支持 socks5://、http://、https:// 格式；空字符串时回退到全局客户端。
func OutboundHTTPClientWithProxy(timeout time.Duration, proxyURL string) *http.Client {
	proxyURL = strings.TrimSpace(proxyURL)
	if proxyURL == "" {
		return OutboundHTTPClient(timeout)
	}
	transport := cachedOutboundTransportWithProxy(proxyURL)
	if transport == nil {
		return &http.Client{Transport: rejectingTransport{err: errors.New("渠道代理地址无效")}, Timeout: timeout}
	}
	return &http.Client{
		Transport: transport,
		Timeout:   timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxOutboundRedirects {
				return errors.New("外部服务重定向次数过多")
			}
			stripSensitiveRedirectHeaders(req, via)
			_, err := ValidateOutboundURLWithProxy(req.URL.String(), proxyURL)
			return err
		},
	}
}

type rejectingTransport struct{ err error }

func (t rejectingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, t.err
}

func CustomRelayHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Transport: customRelayTransport,
		Timeout:   timeout,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return errors.New("自定义渠道中转不允许重定向")
		},
	}
}

// UserMediaHTTPClient 禁用环境变量代理且严格校验每一跳重定向，用于用户触发的远程媒体下载/导入。
func UserMediaHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Transport: customRelayTransport,
		Timeout:   timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxOutboundRedirects {
				return errors.New("外部服务重定向次数过多")
			}
			stripSensitiveRedirectHeaders(req, via)
			_, err := ValidateUserMediaURL(req.URL.String())
			return err
		},
	}
}

// UserMediaStreamingHTTPClient 用于用户触发的大媒体流式读取，禁用环境变量代理并保留 30s 首包响应超时。
func UserMediaStreamingHTTPClient() *http.Client {
	return &http.Client{
		Transport: customRelayStreamingTransport,
		Timeout:   0,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxOutboundRedirects {
				return errors.New("外部服务重定向次数过多")
			}
			stripSensitiveRedirectHeaders(req, via)
			_, err := ValidateUserMediaURL(req.URL.String())
			return err
		},
	}
}

// ApplyDefaultOutboundHeaders 为所有服务端出网请求提供可识别的产品标识，
// 避免 Go 默认 User-Agent 被部分 WAF 或中转网关拦截。
func ApplyDefaultOutboundHeaders(req *http.Request) {
	if req != nil && strings.TrimSpace(req.Header.Get("User-Agent")) == "" {
		req.Header.Set("User-Agent", DefaultOutboundUserAgent)
	}
}

// NormalizeOutboundHeaders 是自定义 Header 的安全边界：允许业务/WAF 校验头和 User-Agent，
// 但禁止覆盖鉴权、请求体协议、代理内部头及 hop-by-hop 头。
func NormalizeOutboundHeaders(headers []OutboundHeader) ([]OutboundHeader, error) {
	if len(headers) > maxOutboundHeaderCount {
		return nil, BadAuthRequest(fmt.Sprintf("自定义请求头最多支持 %d 项", maxOutboundHeaderCount))
	}
	seen := make(map[string]struct{}, len(headers))
	normalized := make([]OutboundHeader, 0, len(headers))
	totalBytes := 0
	for _, item := range headers {
		name := strings.TrimSpace(item.Name)
		value := strings.TrimSpace(item.Value)
		if name == "" && value == "" {
			continue
		}
		if name == "" || !validOutboundHeaderName(name) {
			return nil, BadAuthRequest("自定义请求头名称无效，请使用标准 HTTP Header 名称")
		}
		name = http.CanonicalHeaderKey(name)
		lowerName := strings.ToLower(name)
		if blockedOutboundHeader(lowerName) {
			return nil, BadAuthRequest("请求头 " + name + " 由系统管理，不允许自定义")
		}
		if _, exists := seen[lowerName]; exists {
			return nil, BadAuthRequest("自定义请求头不能重复：" + name)
		}
		if !validOutboundHeaderValue(value) {
			return nil, BadAuthRequest("请求头 " + name + " 的值包含非法控制字符")
		}
		if len(name) > 128 || len(value) > 4096 {
			return nil, BadAuthRequest("单个自定义请求头名称或值过长")
		}
		totalBytes += len(name) + len(value)
		if totalBytes > maxOutboundHeaderBytes {
			return nil, BadAuthRequest("自定义请求头总大小不能超过 16KB")
		}
		seen[lowerName] = struct{}{}
		normalized = append(normalized, OutboundHeader{Name: name, Value: value})
	}
	return normalized, nil
}

func ApplyOutboundHeaders(req *http.Request, headers []OutboundHeader) {
	if req == nil {
		return
	}
	for _, item := range headers {
		req.Header.Set(item.Name, item.Value)
	}
}

func EncodeOutboundHeadersJSON(headers []OutboundHeader) (string, error) {
	normalized, err := NormalizeOutboundHeaders(headers)
	if err != nil {
		return "", err
	}
	data, err := json.Marshal(normalized)
	return string(data), err
}

func ParseOutboundHeadersJSON(raw string) ([]OutboundHeader, error) {
	if strings.TrimSpace(raw) == "" {
		return []OutboundHeader{}, nil
	}
	var headers []OutboundHeader
	if err := json.Unmarshal([]byte(raw), &headers); err != nil {
		return nil, errors.New("渠道自定义请求头配置损坏")
	}
	return NormalizeOutboundHeaders(headers)
}

func DecodeRelayOutboundHeaders(encoded string) ([]OutboundHeader, error) {
	if strings.TrimSpace(encoded) == "" {
		return []OutboundHeader{}, nil
	}
	if len(encoded) > (maxOutboundHeaderBytes*2)+1024 {
		return nil, BadAuthRequest("自定义请求头配置过大")
	}
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, BadAuthRequest("自定义请求头编码无效")
	}
	var headers []OutboundHeader
	if err := json.Unmarshal(data, &headers); err != nil {
		return nil, BadAuthRequest("自定义请求头格式无效")
	}
	return NormalizeOutboundHeaders(headers)
}

func validOutboundHeaderName(name string) bool {
	if name == "" {
		return false
	}
	for index := 0; index < len(name); index++ {
		char := name[index]
		if (char >= 'a' && char <= 'z') || (char >= 'A' && char <= 'Z') || (char >= '0' && char <= '9') || strings.ContainsRune("!#$%&'*+-.^_`|~", rune(char)) {
			continue
		}
		return false
	}
	return true
}

func validOutboundHeaderValue(value string) bool {
	for index := 0; index < len(value); index++ {
		char := value[index]
		if char == '\t' || char >= 32 && char != 127 {
			continue
		}
		return false
	}
	return true
}

func blockedOutboundHeader(name string) bool {
	switch name {
	case "authorization", "proxy-authorization", "cookie", "set-cookie", "host", "content-length", "content-type", "accept", "connection", "proxy-connection", "keep-alive", "transfer-encoding", "te", "trailer", "upgrade", "forwarded", "x-goog-api-key", "x-api-key", "api-key":
		return true
	}
	return strings.HasPrefix(name, "x-canvas-") || strings.HasPrefix(name, "x-forwarded-")
}

func resolveAndDialPinned(
	ctx context.Context,
	dialer *net.Dialer,
	resolveHost func(context.Context, string) ([]net.IP, error),
	network string,
	host string,
	port string,
) (net.Conn, error) {
	dnsCtx, dnsCancel := context.WithTimeout(ctx, outboundDNSLookupTimeout)
	addresses, err := resolveHost(dnsCtx, host)
	dnsCancel()
	if err != nil {
		return nil, err
	}
	return dialResolvedAddresses(ctx, dialer.DialContext, network, port, addresses, happyEyeballsFallback)
}

func interleaveDualStackIPs(addresses []net.IP) []net.IP {
	if len(addresses) <= 1 {
		return addresses
	}
	var primary, secondary []net.IP
	firstIsV4 := addresses[0].To4() != nil
	for _, ip := range addresses {
		if ip == nil {
			continue
		}
		if (ip.To4() != nil) == firstIsV4 {
			primary = append(primary, ip)
		} else {
			secondary = append(secondary, ip)
		}
	}
	ordered := make([]net.IP, 0, len(primary)+len(secondary))
	for i := 0; i < len(primary) || i < len(secondary); i++ {
		if i < len(primary) {
			ordered = append(ordered, primary[i])
		}
		if i < len(secondary) {
			ordered = append(ordered, secondary[i])
		}
	}
	return ordered
}

type dialAttemptResult struct {
	conn net.Conn
	err  error
}

// dialResolvedAddresses implements RFC 6555 style staggered parallel dialing across
// DNS-pinned IPs so a blackholed IPv6 address does not stall IPv4 fallback for 15s+.
func dialResolvedAddresses(
	ctx context.Context,
	dialFn func(context.Context, string, string) (net.Conn, error),
	network string,
	port string,
	addresses []net.IP,
	fallbackDelay time.Duration,
) (net.Conn, error) {
	ordered := interleaveDualStackIPs(addresses)
	if len(ordered) == 0 {
		return nil, errors.New("no resolved addresses")
	}
	if len(ordered) == 1 {
		return dialFn(ctx, network, net.JoinHostPort(ordered[0].String(), port))
	}
	if fallbackDelay <= 0 {
		fallbackDelay = happyEyeballsFallback
	}

	raceCtx, raceCancel := context.WithCancel(ctx)
	results := make(chan dialAttemptResult, len(ordered))
	var wg sync.WaitGroup
	launch := func(ip net.IP) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			conn, err := dialFn(raceCtx, network, net.JoinHostPort(ip.String(), port))
			results <- dialAttemptResult{conn: conn, err: err}
		}()
	}

	nextIdx := 0
	inFlight := 0
	launch(ordered[nextIdx])
	nextIdx++
	inFlight++

	timer := time.NewTimer(fallbackDelay)
	defer timer.Stop()

	var lastErr error
	drainOnExit := func() {
		raceCancel()
		go func() {
			wg.Wait()
			close(results)
			for res := range results {
				if res.conn != nil {
					_ = res.conn.Close()
				}
			}
		}()
	}

	for inFlight > 0 || nextIdx < len(ordered) {
		var timerCh <-chan time.Time
		if nextIdx < len(ordered) {
			timerCh = timer.C
		}
		select {
		case res := <-results:
			inFlight--
			if res.conn != nil {
				drainOnExit()
				return res.conn, nil
			}
			if res.err != nil {
				lastErr = res.err
			}
			// Fast-fail on immediate error (e.g. ECONNREFUSED) by launching next IP right away.
			if nextIdx < len(ordered) && raceCtx.Err() == nil {
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				launch(ordered[nextIdx])
				nextIdx++
				inFlight++
				if nextIdx < len(ordered) {
					timer.Reset(fallbackDelay)
				}
			}
		case <-timerCh:
			if nextIdx < len(ordered) && raceCtx.Err() == nil {
				launch(ordered[nextIdx])
				nextIdx++
				inFlight++
				if nextIdx < len(ordered) {
					timer.Reset(fallbackDelay)
				}
			}
		case <-ctx.Done():
			drainOnExit()
			if lastErr != nil {
				return nil, lastErr
			}
			return nil, ctx.Err()
		}
	}
	raceCancel()
	if lastErr == nil {
		lastErr = errors.New("dial failed")
	}
	return nil, lastErr
}

func newOutboundTransport(resolveHost func(context.Context, string) ([]net.IP, error), allowEnvProxy bool) *http.Transport {
	dialer := &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}
	var proxyFunc func(*http.Request) (*url.URL, error)
	if allowEnvProxy {
		proxyFunc = outboundProxyFromEnvironment
	}
	return &http.Transport{
		Proxy: proxyFunc,
		DialContext: func(ctx context.Context, network string, address string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(address)
			if err != nil {
				return nil, err
			}
			// 仅精确匹配环境变量代理的 host:port，防止 127.0.0.1 代理豁免本机其他内网端口。
			if allowEnvProxy && configuredProxyAddress(host, port) {
				return dialer.DialContext(ctx, network, address)
			}
			return resolveAndDialPinned(ctx, dialer, resolveHost, network, host, port)
		},
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   20,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   15 * time.Second,
		ExpectContinueTimeout: time.Second,
		ResponseHeaderTimeout: 10 * time.Minute,
	}
}

func newOutboundStreamingTransport(resolveHost func(context.Context, string) ([]net.IP, error), allowEnvProxy bool) *http.Transport {
	transport := newOutboundTransport(resolveHost, allowEnvProxy)
	transport.ResponseHeaderTimeout = 30 * time.Second
	return transport
}

func outboundProxyFromEnvironment(req *http.Request) (*url.URL, error) {
	if req == nil || req.URL == nil {
		return nil, nil
	}
	key := os.Getenv("HTTP_PROXY") + "\x00" + os.Getenv("HTTPS_PROXY") + "\x00" + os.Getenv("NO_PROXY") + "\x00" +
		os.Getenv("http_proxy") + "\x00" + os.Getenv("https_proxy") + "\x00" + os.Getenv("no_proxy")
	envProxyMu.RLock()
	fn := cachedEnvProxyFunc
	hit := key == cachedEnvProxyKey && fn != nil
	envProxyMu.RUnlock()
	if !hit {
		fn = httpproxy.FromEnvironment().ProxyFunc()
		envProxyMu.Lock()
		cachedEnvProxyKey = key
		cachedEnvProxyFunc = fn
		envProxyMu.Unlock()
	}
	return fn(req.URL)
}

// newOutboundTransportWithProxy 创建使用指定代理的 Transport。
// 支持 socks5://、socks5h://、http://、https://；返回 nil 表示代理 URL 无效。
// 目标主机名不做本地解析，直接交给代理服务器远端解析（socks5 与 socks5h 同义）。
// 本地 DNS 在 TUN/VPN 模式下会返回 fake-ip，若先本地解析再经代
// 理连接会导致远端拿到不可达的假 IP；交给远端解析可避免此问题。
func newOutboundTransportWithProxy(proxyURL string) *http.Transport {
	parsed, err := ValidateProxyURL(proxyURL)
	if err != nil || parsed == nil {
		return nil
	}
	scheme := strings.ToLower(parsed.Scheme)
	forwardDialer := &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}

	transport := &http.Transport{
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   20,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   15 * time.Second,
		ExpectContinueTimeout: time.Second,
		ResponseHeaderTimeout: 10 * time.Minute,
	}

	switch scheme {
	case "socks5", "socks5h":
		transport.Proxy = nil
		d, derr := proxy.FromURL(parsed, forwardDialer)
		if derr != nil {
			return nil
		}
		contextDialer, ok := d.(proxy.ContextDialer)
		if !ok {
			return nil
		}
		transport.DialContext = contextDialer.DialContext
	case "http", "https":
		transport.Proxy = http.ProxyURL(parsed)
		transport.DialContext = forwardDialer.DialContext
	default:
		return nil
	}

	return transport
}

func configuredProxyAddress(host, port string) bool {
	host = normalizeOutboundHost(host)
	port = strings.TrimSpace(port)
	if host == "" || port == "" {
		return false
	}
	for _, name := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy"} {
		raw := strings.TrimSpace(os.Getenv(name))
		if raw == "" {
			continue
		}
		if !strings.Contains(raw, "://") {
			raw = "http://" + raw
		}
		parsed, err := url.Parse(raw)
		if err != nil || normalizeOutboundHost(parsed.Hostname()) != host {
			continue
		}
		proxyPort := parsed.Port()
		if proxyPort == "" {
			switch strings.ToLower(parsed.Scheme) {
			case "https":
				proxyPort = "443"
			case "socks5", "socks5h":
				proxyPort = "1080"
			default:
				proxyPort = "80"
			}
		}
		if proxyPort == port {
			return true
		}
	}
	return false
}

func ValidateOutboundHost(host string) error {
	ctx, cancel := context.WithTimeout(context.Background(), outboundDNSLookupTimeout)
	defer cancel()
	_, err := resolveOutboundHost(ctx, host)
	return err
}

func validateCustomRelayHost(host string) error {
	ctx, cancel := context.WithTimeout(context.Background(), outboundDNSLookupTimeout)
	defer cancel()
	_, err := resolveCustomRelayHost(ctx, host)
	return err
}

func resolveOutboundHost(ctx context.Context, host string) ([]net.IP, error) {
	host = normalizeOutboundHost(host)
	return resolveOutboundHostWithPolicy(ctx, host, allowPrivateUpstreams() || AllowedPrivateUpstreamHost(host))
}

func resolveCustomRelayHost(ctx context.Context, host string) ([]net.IP, error) {
	host = normalizeOutboundHost(host)
	allowPrivateHost := AllowedPrivateUpstreamHost(host)
	addresses, err := resolveOutboundHostWithPolicy(ctx, host, allowPrivateHost)
	if err != nil {
		return nil, err
	}
	if !allowPrivateHost {
		for _, ip := range addresses {
			if blockedCustomRelayIP(ip) {
				return nil, BadAuthRequest("不允许访问保留地址或特殊用途地址")
			}
		}
	}
	return addresses, nil
}

func resolveOutboundHostWithPolicy(ctx context.Context, host string, allowPrivateHost bool) ([]net.IP, error) {
	if host == "" {
		return nil, BadAuthRequest("外部服务域名无效")
	}
	if !allowPrivateHost && (host == "localhost" || strings.HasSuffix(host, ".localhost")) {
		return nil, BadAuthRequest("不允许访问本机或内网地址")
	}
	addresses, err := net.DefaultResolver.LookupIP(ctx, "ip", host)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		failure := kernel.WrapAppError(http.StatusBadGateway, "外部服务域名解析失败，请检查渠道域名和后端 DNS 配置", err)
		failure.Reason = kernel.ReasonUpstreamDNSFailed
		return nil, failure
	}
	if len(addresses) == 0 {
		failure := kernel.NewAppError(http.StatusBadGateway, "外部服务域名没有可用地址，请检查渠道域名和后端 DNS 配置")
		failure.Reason = kernel.ReasonUpstreamDNSFailed
		return nil, failure
	}
	if !allowPrivateHost {
		for _, ip := range addresses {
			if blockedOutboundIP(ip) {
				return nil, BadAuthRequest("不允许访问本机、内网或链路本地地址")
			}
		}
	}
	return addresses, nil
}

func cachedOutboundTransportWithProxy(proxyURL string) *http.Transport {
	parsed, err := ValidateProxyURL(proxyURL)
	if err != nil || parsed == nil {
		return nil
	}
	key := parsed.String()
	proxyTransportMu.Lock()
	if existing, ok := proxyTransportCache[key]; ok {
		proxyTransportMu.Unlock()
		return existing
	}
	proxyTransportMu.Unlock()

	created := newOutboundTransportWithProxy(key)
	if created == nil {
		return nil
	}
	var evicted *http.Transport
	proxyTransportMu.Lock()
	if existing, ok := proxyTransportCache[key]; ok {
		proxyTransportMu.Unlock()
		created.CloseIdleConnections()
		return existing
	}
	if len(proxyTransportCache) >= maxProxyTransports && len(proxyTransportOrder) > 0 {
		oldest := proxyTransportOrder[0]
		proxyTransportOrder = proxyTransportOrder[1:]
		evicted = proxyTransportCache[oldest]
		delete(proxyTransportCache, oldest)
	}
	proxyTransportCache[key] = created
	proxyTransportOrder = append(proxyTransportOrder, key)
	proxyTransportMu.Unlock()
	if evicted != nil {
		evicted.CloseIdleConnections()
	}
	return created
}

func blockedOutboundIP(ip net.IP) bool {
	if ip == nil || ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalMulticast() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() || ip.IsMulticast() {
		return true
	}
	address, ok := netip.AddrFromSlice(ip)
	if !ok {
		return true
	}
	address = address.Unmap()
	for _, prefix := range blockedOutboundPrefixes {
		if prefix.Contains(address) {
			return true
		}
	}
	return false
}

func blockedCustomRelayIP(ip net.IP) bool {
	if blockedOutboundIP(ip) {
		return true
	}
	address, ok := netip.AddrFromSlice(ip)
	if !ok {
		return true
	}
	address = address.Unmap()
	for _, prefix := range blockedCustomRelayPrefixes {
		if prefix.Contains(address) {
			return true
		}
	}
	return false
}

func IsPublicHTTPSMediaURL(raw string) bool {
	return IsPublicMediaURL(raw, false)
}

func IsPublicMediaURL(raw string, allowHTTP bool) bool {
	parsed, err := url.ParseRequestURI(raw)
	if err != nil || parsed.User != nil || (parsed.Scheme != "https" && !(allowHTTP && parsed.Scheme == "http")) {
		return false
	}
	host := strings.ToLower(strings.TrimSuffix(parsed.Hostname(), "."))
	if isSuspiciousNonCanonicalIPLiteral(host) {
		return false
	}
	if ip := net.ParseIP(host); ip != nil {
		return !blockedCustomRelayIP(ip)
	}
	return strings.Contains(host, ".") && !strings.ContainsAny(host, ":%") && !strings.HasSuffix(host, ".localhost") && !strings.HasSuffix(host, ".local")
}

func allowPrivateUpstreams() bool {
	value := strings.ToLower(strings.TrimSpace(os.Getenv("CANVAS_ALLOW_PRIVATE_UPSTREAMS")))
	return value == "1" || value == "true" || value == "yes"
}

// allowedPrivateUpstreamHost lets operators pin only explicitly trusted upstream
// hostnames to an internal route without disabling SSRF protection for every URL.
func AllowedPrivateUpstreamHost(host string) bool {
	host = normalizeOutboundHost(host)
	if host == "" {
		return false
	}
	for _, configured := range strings.Split(os.Getenv("CANVAS_ALLOWED_PRIVATE_UPSTREAM_HOSTS"), ",") {
		if normalizeOutboundHost(configured) == host {
			return true
		}
	}
	return false
}

func normalizeOutboundHost(host string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
}
