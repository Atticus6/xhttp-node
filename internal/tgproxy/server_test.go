package tgproxy

import (
	"bytes"
	"encoding/binary"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

var testHandshake = []byte{0x10, 0, 0, 0, 0, 0, 0, 1, 1}

func newTestProxy(t *testing.T, cfg Config) *Server {
	t.Helper()
	if cfg.Secret == "" {
		cfg.Secret = testVectorSecret
	}
	srv, err := New(cfg, defaultLogger{})
	if err != nil {
		t.Fatal(err)
	}
	return srv
}

func TestGatePage(t *testing.T) {
	srv := newTestProxy(t, Config{})
	sig, err := srv.BridgeSignature("node.example.com")
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "https://node.example.com/?bridge="+sig, nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	res := rec.Result()
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", res.StatusCode)
	}
	if res.Header.Get("Cache-Control") != "no-store" {
		t.Fatal("缺少 Cache-Control: no-store")
	}
	if res.Header.Get("Referrer-Policy") != "no-referrer" {
		t.Fatal("缺少 Referrer-Policy")
	}
	if res.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal("缺少 nosniff")
	}
	csp := res.Header.Get("Content-Security-Policy")
	if !strings.Contains(csp, "frame-ancestors http://127.0.0.1:*") ||
		!strings.Contains(csp, "connect-src 'self' wss://node.example.com") ||
		!strings.Contains(csp, "script-src 'nonce-") {
		t.Fatalf("CSP 不符合预期: %s", csp)
	}
	body, _ := io.ReadAll(res.Body)
	text := string(body)
	if !strings.Contains(text, "https://node.example.com") {
		t.Fatal("页面未写入 origin")
	}
	if strings.Contains(text, "__NONCE__") || strings.Contains(text, "__ORIGIN__") || strings.Contains(text, "__BOOTSTRAP__") {
		t.Fatal("页面仍有未替换的占位符")
	}
	if !strings.Contains(text, "oxy-init") || !strings.Contains(text, "oxy-lane-v1") {
		t.Fatal("页面脚本缺少协议标识")
	}
	// 页面脚本用 'tpr'+'oxy-lane-v1' 拼出子协议，服务端必须使用完全一致的字符串。
	if !strings.Contains(text, "'tpr'+'oxy-lane-v1.") {
		t.Fatal("页面脚本的 lane 子协议标识发生变化，需同步服务端")
	}
	if !strings.Contains(res.Header.Get("Permissions-Policy"), "camera=()") {
		t.Fatal("Permissions-Policy 不符合预期")
	}
}

func TestGateRejectsInvalidRequests(t *testing.T) {
	srv := newTestProxy(t, Config{})
	sig, err := srv.BridgeSignature("node.example.com")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name   string
		method string
		target string
	}{
		{"签名错误", http.MethodGet, "https://node.example.com/?bridge=" + strings.Repeat("A", 43)},
		{"多余参数", http.MethodGet, "https://node.example.com/?bridge=" + sig + "&x=1"},
		{"缺少签名", http.MethodGet, "https://node.example.com/?bridge="},
		{"POST", http.MethodPost, "https://node.example.com/?bridge=" + sig},
		{"域名不匹配", http.MethodGet, "https://other.example.com/?bridge=" + sig},
		{"非法域名", http.MethodGet, "https://localhost/?bridge=" + sig},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(tc.method, tc.target, nil)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s: status = %d, want 404", tc.name, rec.Code)
		}
	}
}

func TestSessionAPI(t *testing.T) {
	srv := newTestProxy(t, Config{})
	ts := httptest.NewServer(srv)
	defer ts.Close()

	post := func(auth, contentType string, body []byte) *http.Response {
		req, err := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/session", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if auth != "" {
			req.Header.Set("Authorization", "Bearer "+auth)
		}
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}

	// 正常创建
	res := post(srv.mintBootstrap(), "application/octet-stream", testHandshake)
	body, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("创建会话 status = %d", res.StatusCode)
	}
	if res.Header.Get("X-Carrier-Mode") != "websocket-lanes" {
		t.Fatal("缺少 X-Carrier-Mode")
	}
	if res.Header.Get("Cache-Control") != "no-store" {
		t.Fatal("缺少 Cache-Control")
	}
	token := res.Header.Get("X-Session-Token")
	if !srv.sigCheck(token, srv.seed, sessionKind) {
		t.Fatal("会话令牌无效")
	}
	wantWelcome, _ := encFrame(frameWelcome, 0, nil)
	if !bytes.Equal(body, wantWelcome) {
		t.Fatalf("welcome = %x, want %x", body, wantWelcome)
	}

	// 直接使用 seed 也可以创建
	res = post(srv.seed, "application/octet-stream", testHandshake)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("seed 创建会话 status = %d", res.StatusCode)
	}

	// 各类非法请求
	bad := []struct {
		name string
		auth string
		ct   string
		body []byte
	}{
		{"无认证", "", "application/octet-stream", testHandshake},
		{"错误令牌", strings.Repeat("A", 43), "application/octet-stream", testHandshake},
		{"错误 Content-Type", srv.mintBootstrap(), "text/plain", testHandshake},
		{"错误握手", srv.mintBootstrap(), "application/octet-stream", []byte{1, 2, 3}},
		{"握手版本错误", srv.mintBootstrap(), "application/octet-stream", []byte{0x10, 0, 0, 0, 0, 0, 0, 2, 1}},
	}
	for _, tc := range bad {
		res = post(tc.auth, tc.ct, tc.body)
		_ = res.Body.Close()
		if res.StatusCode != http.StatusNotFound {
			t.Fatalf("%s: status = %d, want 404", tc.name, res.StatusCode)
		}
	}

	// DELETE 注销会话
	delReq, _ := http.NewRequest(http.MethodDelete, ts.URL+"/api/v1/session", nil)
	delReq.Header.Set("Authorization", "Bearer "+token)
	delRes, err := http.DefaultClient.Do(delReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = delRes.Body.Close()
	if delRes.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE status = %d", delRes.StatusCode)
	}
	// 无效 DELETE
	delReq2, _ := http.NewRequest(http.MethodDelete, ts.URL+"/api/v1/session", nil)
	delReq2.Header.Set("Authorization", "Bearer invalid")
	delRes2, err := http.DefaultClient.Do(delReq2)
	if err != nil {
		t.Fatal(err)
	}
	_ = delRes2.Body.Close()
	if delRes2.StatusCode != http.StatusNotFound {
		t.Fatalf("非法 DELETE status = %d", delRes2.StatusCode)
	}
	// 注销后的令牌不能再建立 lane（409）
	_, resp, err := dialLane(ts.URL, "tproxy-lane-v1."+token+".1", ts.URL)
	if err == nil || resp == nil || resp.StatusCode != http.StatusConflict {
		t.Fatalf("注销后连接 lane 应返回 409: err=%v resp=%v", err, resp)
	}
}

func dialLane(baseURL, proto, origin string) (*websocket.Conn, *http.Response, error) {
	wsURL := "ws" + strings.TrimPrefix(baseURL, "http") + "/api/v1/ws"
	header := http.Header{}
	if origin != "" {
		header.Set("Origin", origin)
	}
	dialer := websocket.Dialer{Subprotocols: []string{proto}}
	return dialer.Dial(wsURL, header)
}

func TestLaneRejectsInvalidHandshake(t *testing.T) {
	srv := newTestProxy(t, Config{})
	ts := httptest.NewServer(srv)
	defer ts.Close()
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/session", bytes.NewReader(testHandshake))
	req.Header.Set("Authorization", "Bearer "+srv.mintBootstrap())
	req.Header.Set("Content-Type", "application/octet-stream")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	token := res.Header.Get("X-Session-Token")

	if _, resp, err := dialLane(ts.URL, "tproxy-lane-v1."+token+".1", "http://evil.example"); err == nil || resp == nil || resp.StatusCode != http.StatusNotFound {
		t.Fatalf("跨域 Origin 应被拒绝: err=%v resp=%v", err, resp)
	}
	if _, resp, err := dialLane(ts.URL, "wrong."+token+".1", ts.URL); err == nil || resp == nil || resp.StatusCode != http.StatusNotFound {
		t.Fatalf("错误子协议应被拒绝: err=%v resp=%v", err, resp)
	}
	if _, resp, err := dialLane(ts.URL, "tproxy-lane-v1.invalid.1", ts.URL); err == nil || resp == nil || resp.StatusCode != http.StatusNotFound {
		t.Fatalf("错误令牌应被拒绝: err=%v resp=%v", err, resp)
	}
	// 非 WebSocket 请求
	httpRes, err := http.Get(ts.URL + "/api/v1/ws")
	if err != nil {
		t.Fatal(err)
	}
	_ = httpRes.Body.Close()
	if httpRes.StatusCode != http.StatusNotFound {
		t.Fatalf("普通 GET /api/v1/ws status = %d", httpRes.StatusCode)
	}
}

func TestLaneLeaseConflict(t *testing.T) {
	srv := newTestProxy(t, Config{})
	ts := httptest.NewServer(srv)
	defer ts.Close()
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/session", bytes.NewReader(testHandshake))
	req.Header.Set("Authorization", "Bearer "+srv.mintBootstrap())
	req.Header.Set("Content-Type", "application/octet-stream")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	token := res.Header.Get("X-Session-Token")
	proto := "tproxy-lane-v1." + token + ".1"
	conn, _, err := dialLane(ts.URL, proto, ts.URL)
	if err != nil {
		t.Fatalf("首次连接 lane 失败: %v", err)
	}
	defer conn.Close()
	if conn.Subprotocol() != proto {
		t.Fatalf("子协议 = %q", conn.Subprotocol())
	}
	if _, resp, err := dialLane(ts.URL, proto, ts.URL); err == nil || resp == nil || resp.StatusCode != http.StatusConflict {
		t.Fatalf("重复 lane id 应返回 409: err=%v resp=%v", err, resp)
	}
}

func TestLaneEndToEnd(t *testing.T) {
	var (
		upMu      sync.Mutex
		upTarget  = -1
		upMedia   = false
		upPackets [][]byte
		upWire    []byte
	)
	upgrader := websocket.Upgrader{
		Subprotocols: []string{"binary"},
		CheckOrigin:  func(*http.Request) bool { return true },
	}
	responsePlain := []byte("telegram-downstream-payload")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/apiws" {
			http.NotFound(w, r)
			return
		}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		mt, wire, err := conn.ReadMessage()
		if err != nil || mt != websocket.BinaryMessage || len(wire) != 64 {
			return
		}
		inCipher, err := newCTRCipher(wire, nil, false)
		if err != nil {
			return
		}
		plainHead := inCipher.crypt(wire)
		_, target, media, err := parseHead(plainHead)
		if err != nil {
			return
		}
		upMu.Lock()
		upTarget = target
		upMedia = media
		upWire = append([]byte(nil), wire...)
		upMu.Unlock()

		outCipher, err := newCTRCipher(wire, nil, true)
		if err != nil {
			return
		}
		mt, msg, err := conn.ReadMessage()
		if err != nil || mt != websocket.BinaryMessage {
			return
		}
		plain := inCipher.crypt(msg)
		upMu.Lock()
		upPackets = append(upPackets, append([]byte(nil), plain...))
		upMu.Unlock()
		if err := conn.WriteMessage(websocket.BinaryMessage, outCipher.crypt(responsePlain)); err != nil {
			return
		}
		// 让服务端观察到上游关闭，验证 close 帧下发。
		time.Sleep(20 * time.Millisecond)
	}))

	var (
		upstreamCalledMu sync.Mutex
		upstreamCalled   bool
	)
	srv := newTestProxy(t, Config{
		UpstreamURLs: func(target int, media bool) []string {
			upstreamCalledMu.Lock()
			upstreamCalled = true
			upstreamCalledMu.Unlock()
			return []string{"ws" + strings.TrimPrefix(upstream.URL, "http") + "/apiws"}
		},
	})
	gateway := httptest.NewServer(srv)
	defer gateway.Close()
	defer upstream.Close()

	req, _ := http.NewRequest(http.MethodPost, gateway.URL+"/api/v1/session", bytes.NewReader(testHandshake))
	req.Header.Set("Authorization", "Bearer "+srv.mintBootstrap())
	req.Header.Set("Content-Type", "application/octet-stream")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	token := res.Header.Get("X-Session-Token")

	const laneID = 7
	proto := "tproxy-lane-v1." + token + ".7"
	conn, _, err := dialLane(gateway.URL, proto, gateway.URL)
	if err != nil {
		t.Fatalf("连接 lane 失败: %v", err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))

	// 构造客户端 MTProto 头与一个 0xdd 模式数据包。
	rawHead := mustHex(t, testVectorCTRHead)
	mode, target, media, err := parseHead(rawHead)
	if err != nil || mode != 0xdd || target != 1 || media {
		t.Fatalf("测试头参数错误: %x %d %v %v", mode, target, media, err)
	}
	skey := srv.key
	clientEnc, err := newCTRCipher(rawHead, skey, false)
	if err != nil {
		t.Fatal(err)
	}
	clientDec, err := newCTRCipher(rawHead, skey, true)
	if err != nil {
		t.Fatal(err)
	}
	// 客户端混淆头：前 56 字节保持明文（服务端据此派生密钥），后 8 字节为密文。
	encHead := clientEnc.crypt(rawHead)
	copy(encHead[:56], rawHead[:56])
	payload := []byte("abcdefgh")
	packet := make([]byte, 4+len(payload))
	binary.LittleEndian.PutUint32(packet[:4], uint32(len(payload)))
	copy(packet[4:], payload)
	encPacket := clientEnc.crypt(packet)
	firstData := append(append([]byte(nil), encHead...), encPacket...)

	openFrame, _ := encFrame(frameOpen, laneID, nil)
	dataFrame, _ := encFrame(frameData, laneID, firstData)
	if err := conn.WriteMessage(websocket.BinaryMessage, openFrame); err != nil {
		t.Fatal(err)
	}
	if err := conn.WriteMessage(websocket.BinaryMessage, dataFrame); err != nil {
		t.Fatal(err)
	}

	var (
		sawWindow  bool
		sawClose   bool
		downstream []byte
	)
	for !sawClose {
		mt, msg, err := conn.ReadMessage()
		if err != nil {
			if !sawClose {
				t.Fatalf("读取 lane 消息失败: %v", err)
			}
			break
		}
		if mt != websocket.BinaryMessage {
			t.Fatal("服务端应发送二进制消息")
		}
		frames, err := splitFrames(msg)
		if err != nil {
			t.Fatalf("解析服务端帧失败: %v", err)
		}
		for _, f := range frames {
			if f.sid != laneID {
				t.Fatalf("服务端帧 sid = %d", f.sid)
			}
			switch f.typ {
			case frameWindow:
				delta := binary.BigEndian.Uint32(f.payload)
				if int(delta) != len(firstData) {
					t.Fatalf("窗口增量 = %d, want %d", delta, len(firstData))
				}
				sawWindow = true
			case frameData:
				downstream = append(downstream, clientDec.crypt(f.payload)...)
			case frameClose:
				sawClose = true
			}
		}
	}
	if !sawWindow {
		t.Fatal("未收到窗口恢复帧")
	}
	if !bytes.Equal(downstream, responsePlain) {
		t.Fatalf("下行数据 = %q, want %q", downstream, responsePlain)
	}

	upstreamCalledMu.Lock()
	called := upstreamCalled
	upstreamCalledMu.Unlock()
	if !called {
		t.Fatal("未调用上游地址函数")
	}
	upMu.Lock()
	defer upMu.Unlock()
	if upTarget != 1 || upMedia {
		t.Fatalf("上游 DC 参数 = %d, %v", upTarget, upMedia)
	}
	if len(upPackets) != 1 || !bytes.Equal(upPackets[0], packet) {
		t.Fatalf("上游收到的数据包 = %v, want %x", upPackets, packet)
	}
	// 上游假头前 56 字节为明文随机头，后 8 字节加密；解密后应还原出 mode。
	if len(upWire) != 64 {
		t.Fatalf("上游假头长度 = %d", len(upWire))
	}
	upIn, err := newCTRCipher(upWire, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	plainUp := upIn.crypt(upWire)
	if !bytes.Equal(plainUp[56:60], []byte{0xdd, 0xdd, 0xdd, 0xdd}) {
		t.Fatalf("上游假头 mode 异常: %x", plainUp[56:60])
	}
}

func TestServerCloseClosesLanes(t *testing.T) {
	srv := newTestProxy(t, Config{})
	ts := httptest.NewServer(srv)
	defer ts.Close()
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/session", bytes.NewReader(testHandshake))
	req.Header.Set("Authorization", "Bearer "+srv.mintBootstrap())
	req.Header.Set("Content-Type", "application/octet-stream")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	token := res.Header.Get("X-Session-Token")
	conn, _, err := dialLane(ts.URL, "tproxy-lane-v1."+token+".1", ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	srv.Close()
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	for {
		if _, _, err := conn.ReadMessage(); err != nil {
			return
		}
	}
}
