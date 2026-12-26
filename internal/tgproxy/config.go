// Package tgproxy 实现 Telegram Web Proxy（MTProto over WebSocket）服务端。
//
// 协议与 eooce/Cloudflare-proxy 中的 Telegram WebProxy 保持兼容：
//   - 浏览器页面通过 GET /?bridge=<签名> 下发，页面内嵌客户端 JS；
//   - POST /api/v1/session 校验 bootstrap 令牌并签发会话令牌，DELETE 用于注销；
//   - GET /api/v1/ws 为每条 lane 建立 WebSocket，承载帧化的 MTProto 数据流；
//   - 服务端解密客户端 64 字节混淆头，改写为随机假头后连接
//     kws*.web.telegram.org/apiws，并在两条流之间做 AES-CTR 加解密转换。
package tgproxy

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	// bridgeLabel 是 bridge 页面签名的域分隔标签，与参考实现保持一致。
	bridgeLabel = "tdesktop-web-proxy-bridge-v1"
	// bootstrapKind 是 gate 页面下发的一次性 bootstrap 令牌类型。
	bootstrapKind = "bootstrap"
	// sessionKind 是 /api/v1/session 签发的会话令牌类型。
	sessionKind = "session"
	// bridgeTokenLen 是 base64url(32 字节 HMAC) 的长度，固定 43 字符。
	bridgeTokenLen = 43
)

var (
	uuidRe    = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	secretRe  = regexp.MustCompile(`^(?:[0-9a-f]{32}|(?:dd|ee|ef)[0-9a-f]{32})$`)
	hostLabel = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	tokenRe   = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)
	laneIDRe  = regexp.MustCompile(`^[1-9][0-9]{0,7}$`)
)

// Config 是 Telegram Web Proxy 服务配置。
type Config struct {
	// Secret 是 MTProto 代理密钥，支持 32 位 hex、dd/ee/ef 开头的 34 位 hex，
	// 或去掉连字符后为 32 位 hex 的 UUID。必填。
	Secret string

	// UpstreamURLs 可选覆盖上游 Telegram WebSocket 地址，主要用于测试。
	// target 为 0..4 的 DC 索引，media 表示是否媒体 DC；返回按优先级排列的 ws(s) URL。
	// 为 nil 时使用 Telegram 官方 kws*.web.telegram.org/apiws。
	UpstreamURLs func(target int, media bool) []string
}

// Server 是 Telegram Web Proxy 服务实例，实现 http.Handler。
type Server struct {
	skey         string // 规范化后的密钥字符串
	key          []byte // 由 skey 派生的 16 字节 MTProto 代理密钥
	seed         string // 由 skey 派生的 64 位 hex HMAC 种子，用于签发/校验令牌
	logger       loggerLike
	upstreamURLs func(target int, media bool) []string
	now          func() time.Time
	maxLeases    int

	mu      sync.Mutex
	leases  map[string]*lease
	sessSet map[*laneSession]struct{}
}

// New 校验配置并创建 Telegram Web Proxy 服务。
func New(cfg Config, logger loggerLike) (*Server, error) {
	skey := normHex(cfg.Secret)
	if skey == "" {
		return nil, errors.New("tgproxy: Secret 不能为空")
	}
	key, err := keyFrom(skey, false)
	if err != nil {
		return nil, fmt.Errorf("tgproxy: Secret 格式错误: %w", err)
	}
	if logger == nil {
		logger = defaultLogger{}
	}
	upstream := cfg.UpstreamURLs
	if upstream == nil {
		upstream = defaultUpstreamURLs
	}
	return &Server{
		skey:         skey,
		key:          key,
		seed:         deriveSeed(skey),
		logger:       logger,
		upstreamURLs: upstream,
		now:          time.Now,
		maxLeases:    4096,
		leases:       make(map[string]*lease),
		sessSet:      make(map[*laneSession]struct{}),
	}, nil
}

// NormalizedSecret 返回规范化后的密钥字符串（小写、无 UUID 连字符）。
func (s *Server) NormalizedSecret() string { return s.skey }

// ShareURL 返回 Telegram 客户端使用的 WebProxy 分享链接。
// host 为代理域名（不含协议），例如 node.example.com。
func (s *Server) ShareURL(host string) string {
	return "https://t.me/webproxy?server=" + host + "&secret=" + s.skey
}

// BridgeSignature 计算指定域名的 bridge 页面签名（base64url，43 字符）。
func (s *Server) BridgeSignature(host string) (string, error) {
	host, err := validHost(host)
	if err != nil {
		return "", err
	}
	key, err := keyFrom(s.skey, true)
	if err != nil {
		return "", err
	}
	sig := hmacSHA256(key, []byte(bridgeLabel+"\n"+host))
	return base64.RawURLEncoding.EncodeToString(sig), nil
}

// normHex 把带连字符的 UUID 转成 32 位 hex，其余格式仅做 trim + 小写。
func normHex(v string) string {
	str := strings.ToLower(strings.TrimSpace(v))
	if uuidRe.MatchString(str) {
		return strings.ReplaceAll(str, "-", "")
	}
	return str
}

// keyFrom 解析 MTProto 代理密钥。
// keepTag 为 true 且密钥为 dd 前缀的 34 位 hex 时保留 dd 标签（17 字节），
// 其余情况只取最后 32 位 hex（16 字节），与参考实现一致。
func keyFrom(v string, keepTag bool) ([]byte, error) {
	str := strings.ToLower(strings.TrimSpace(v))
	if !secretRe.MatchString(str) {
		return nil, errors.New("密钥必须是 32 位 hex，或 dd/ee/ef 开头的 34 位 hex")
	}
	if keepTag && len(str) == 34 && strings.HasPrefix(str, "dd") {
		return hex.DecodeString(str)
	}
	return hex.DecodeString(str[len(str)-32:])
}

// hmacSHA256 计算 HMAC-SHA256。
func hmacSHA256(key, msg []byte) []byte {
	m := hmac.New(sha256.New, key)
	_, _ = m.Write(msg)
	return m.Sum(nil)
}

// deriveSeed 派生令牌签名种子：HMAC(boot, HMAC(master, skey)) 的 hex。
// 修改任一标签会让所有已签发令牌失效。
func deriveSeed(rawKey string) string {
	msg := []byte(strings.ToLower(strings.TrimSpace(rawKey)))
	master := hmacSHA256([]byte("tg-webproxy-master-v1"), msg)
	seed := hmacSHA256([]byte("tg-webproxy-boot-v1"), master)
	return hex.EncodeToString(seed)
}

// validHost 校验并规范化域名：只允许小写字母、数字、点和连字符的完整域名。
func validHost(v string) (string, error) {
	host := strings.ToLower(strings.TrimSpace(v))
	host = strings.TrimSuffix(host, ".")
	if host == "" || !strings.Contains(host, ".") || len(host) > 253 || strings.Contains(host, ":") {
		return "", errors.New("非法主机名")
	}
	labels := strings.Split(host, ".")
	for _, label := range labels {
		if !hostLabel.MatchString(label) {
			return "", errors.New("非法主机名")
		}
	}
	return host, nil
}

// randomBytes 返回 n 字节密码学随机数；熵源异常时直接 panic，避免发出可预测令牌。
func randomBytes(n int) []byte {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic("tgproxy: crypto/rand 失败: " + err.Error())
	}
	return b
}

// hmacTag 计算令牌标签：HMAC(seed, kind+"\n"+body) 的前 16 字节。
func hmacTag(seed, kind string, body []byte) []byte {
	msg := make([]byte, len(kind)+1+len(body))
	copy(msg, kind+"\n")
	copy(msg[len(kind)+1:], body)
	return hmacSHA256([]byte(seed), msg)[:16]
}

// mintToken 生成 32 字节令牌：exp(4B BE) | nonce(12B) | HMAC 标签(16B)，base64url 编码。
func mintToken(seed, kind string, expAt time.Time, nonce []byte) string {
	if len(nonce) != 12 {
		nonce = randomBytes(12)
	}
	token := make([]byte, 32)
	expSec := (expAt.UnixMilli() + 999) / 1000
	binary.BigEndian.PutUint32(token[0:4], uint32(expSec))
	copy(token[4:16], nonce)
	copy(token[16:32], hmacTag(seed, kind, token[:16]))
	return base64.RawURLEncoding.EncodeToString(token)
}

// sigCheck 校验令牌签名、编码规范性和过期时间。
func (s *Server) sigCheck(v, seed, kind string) bool {
	if !tokenRe.MatchString(v) {
		return false
	}
	token, err := base64.RawURLEncoding.DecodeString(v)
	if err != nil || len(token) != 32 || base64.RawURLEncoding.EncodeToString(token) != v {
		return false
	}
	body := token[:16]
	exp := binary.BigEndian.Uint32(body[0:4])
	if int64(exp) <= s.now().Unix() {
		return false
	}
	want := hmacTag(seed, kind, body)
	return subtle.ConstantTimeCompare(token[16:], want) == 1
}

// checkSeed 判断 Authorization 是否等于 seed 本身，或是有效的 bootstrap 令牌。
func (s *Server) checkSeed(v string) bool {
	if v == s.seed {
		return true
	}
	return s.sigCheck(v, s.seed, bootstrapKind)
}

// mintBootstrap 签发 gate 页面使用的 bootstrap 令牌（2 分钟有效）。
func (s *Server) mintBootstrap() string {
	return mintToken(s.seed, bootstrapKind, s.now().Add(2*time.Minute), nil)
}

// mintSession 签发会话令牌（5 分钟有效，实际租约在无活动 lane 时过期清理）。
func (s *Server) mintSession() string {
	return mintToken(s.seed, sessionKind, s.now().Add(5*time.Minute), nil)
}

// tokenExpiry 从已校验的令牌中读取过期时间（unix 秒）。
func tokenExpiry(token string) time.Time {
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(raw) < 4 {
		return time.Time{}
	}
	return time.Unix(int64(binary.BigEndian.Uint32(raw[0:4])), 0)
}

// parseBearer 解析 "Bearer <token>" 形式的 Authorization 头。
func parseBearer(h string) string {
	const prefix = "Bearer "
	if !strings.HasPrefix(h, prefix) {
		return ""
	}
	tok := h[len(prefix):]
	if tok == "" || strings.ContainsAny(tok, " \t\r\n") {
		return ""
	}
	return tok
}

// checkBridge 校验 ?bridge= 签名是否与请求域名匹配。
func (s *Server) checkBridge(host, cand string) bool {
	want, err := s.BridgeSignature(host)
	if err != nil || len(cand) != bridgeTokenLen {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(cand), []byte(want)) == 1
}

// loggerLike 抽象日志接口，避免 tgproxy 直接依赖具体 slog 类型。
type loggerLike interface {
	Info(msg string, args ...any)
	Debug(msg string, args ...any)
	Warn(msg string, args ...any)
	Error(msg string, args ...any)
}

// defaultLogger 在未注入日志器时静默丢弃日志。
type defaultLogger struct{}

func (defaultLogger) Info(string, ...any)  {}
func (defaultLogger) Debug(string, ...any) {}
func (defaultLogger) Warn(string, ...any)  {}
func (defaultLogger) Error(string, ...any) {}
