package tgproxy

import (
	"encoding/hex"
	"testing"
	"time"
)

func TestNormHexAndKeyFrom(t *testing.T) {
	uuid := "F0EBD662-288E-42CD-B679-87C4B4F587E4"
	if got := normHex(uuid); got != "f0ebd662288e42cdb67987c4b4f587e4" {
		t.Fatalf("normHex(UUID) = %q", got)
	}
	if got := normHex(" DD" + testVectorSecret + " "); got != "dd"+testVectorSecret {
		t.Fatalf("normHex(dd secret) = %q", got)
	}
	key, err := keyFrom(testVectorSecret, false)
	if err != nil || len(key) != 16 {
		t.Fatalf("keyFrom(32 hex) = %x, %v", key, err)
	}
	keyDD, err := keyFrom(testVectorDDSecret, true)
	if err != nil || len(keyDD) != 17 {
		t.Fatalf("keyFrom(dd, keepTag) = %x, %v", keyDD, err)
	}
	keyDDNoTag, err := keyFrom(testVectorDDSecret, false)
	if err != nil || len(keyDDNoTag) != 16 {
		t.Fatalf("keyFrom(dd) = %x, %v", keyDDNoTag, err)
	}
	if _, err := keyFrom("zz", false); err == nil {
		t.Fatal("非法密钥应报错")
	}
}

func TestDeriveSeedVector(t *testing.T) {
	if got := deriveSeed(testVectorSecret); got != testVectorSeed {
		t.Fatalf("deriveSeed = %s, want %s", got, testVectorSeed)
	}
}

func TestBridgeSignatureVector(t *testing.T) {
	srv, err := New(Config{Secret: testVectorSecret}, nil)
	if err != nil {
		t.Fatal(err)
	}
	sig, err := srv.BridgeSignature(testVectorHost)
	if err != nil {
		t.Fatal(err)
	}
	if sig != testVectorBridge {
		t.Fatalf("BridgeSignature = %s, want %s", sig, testVectorBridge)
	}
	ddSrv, err := New(Config{Secret: testVectorDDSecret}, nil)
	if err != nil {
		t.Fatal(err)
	}
	sigDD, err := ddSrv.BridgeSignature(testVectorHost)
	if err != nil {
		t.Fatal(err)
	}
	if sigDD != testVectorDDBridge {
		t.Fatalf("dd BridgeSignature = %s, want %s", sigDD, testVectorDDBridge)
	}
	if _, err := srv.BridgeSignature("bad host"); err == nil {
		t.Fatal("非法主机名应报错")
	}
}

func TestTokenVectorAndCheck(t *testing.T) {
	srv, err := New(Config{Secret: testVectorSecret}, nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1700000000, 0)
	srv.now = func() time.Time { return now }
	nonce := []byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11}
	exp := time.Unix(1700000100, 0)
	got := mintToken(srv.seed, sessionKind, exp, nonce)
	if got != testVectorToken {
		t.Fatalf("mintToken = %s, want %s", got, testVectorToken)
	}
	if !srv.sigCheck(got, srv.seed, sessionKind) {
		t.Fatal("签名校验应通过")
	}
	if srv.sigCheck(got, srv.seed, bootstrapKind) {
		t.Fatal("kind 不匹配时不应通过")
	}
	if tokenExpiry(got).Unix() != 1700000100 {
		t.Fatalf("tokenExpiry = %d", tokenExpiry(got).Unix())
	}
	// 过期后拒绝
	srv.now = func() time.Time { return time.Unix(1700000100, 0) }
	if srv.sigCheck(got, srv.seed, sessionKind) {
		t.Fatal("过期令牌不应通过")
	}
}

func TestCheckSeedAndHost(t *testing.T) {
	srv, err := New(Config{Secret: testVectorSecret}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !srv.checkSeed(srv.seed) {
		t.Fatal("seed 本身应通过 checkSeed")
	}
	boot := srv.mintBootstrap()
	if !srv.checkSeed(boot) {
		t.Fatal("bootstrap 令牌应通过 checkSeed")
	}
	if srv.checkSeed("invalid") {
		t.Fatal("非法令牌不应通过")
	}
	if _, err := validHost("Example.COM."); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", "localhost", "a b.com", "-a.com", "a..com", "::1", "https://a.com"} {
		if _, err := validHost(bad); err == nil {
			t.Fatalf("validHost(%q) 应失败", bad)
		}
	}
}

func TestNewRejectsBadSecret(t *testing.T) {
	if _, err := New(Config{Secret: ""}, nil); err == nil {
		t.Fatal("空密钥应报错")
	}
	if _, err := New(Config{Secret: "not-hex"}, nil); err == nil {
		t.Fatal("非法密钥应报错")
	}
}

func TestKeyHex(t *testing.T) {
	key, err := keyFrom(testVectorSecret, false)
	if err != nil {
		t.Fatal(err)
	}
	if hex.EncodeToString(key) != testVectorSecret {
		t.Fatalf("key = %x", key)
	}
}
