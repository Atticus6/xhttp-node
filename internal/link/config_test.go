package link

import (
	"encoding/base64"
	"testing"
)

func TestDecodeKey(t *testing.T) {
	raw := testKey(7)
	cases := []string{
		base64.RawURLEncoding.EncodeToString(raw),
		base64.URLEncoding.EncodeToString(raw),
		base64.RawStdEncoding.EncodeToString(raw),
		base64.StdEncoding.EncodeToString(raw),
	}
	for _, value := range cases {
		key, err := DecodeKey(value)
		if err != nil {
			t.Fatalf("%q: %v", value, err)
		}
		if string(key) != string(raw) {
			t.Fatalf("解码结果不一致")
		}
	}
	if _, err := DecodeKey("short"); err == nil {
		t.Fatal("错误长度应失败")
	}
	if _, err := DecodeKey(""); err == nil {
		t.Fatal("空密钥应失败")
	}
}

func TestConfigNormalize(t *testing.T) {
	cfg := Config{Master: " 127.0.0.1:9091 ", NodeID: " n_1 ", Key: testKey(1)}
	if err := cfg.Normalize(); err != nil {
		t.Fatal(err)
	}
	if cfg.Master != "127.0.0.1:9091" || cfg.NodeID != "n_1" || cfg.Name == "" ||
		cfg.MaxSessions != 256 || cfg.Heartbeat == 0 || cfg.IdleTimeout == 0 {
		t.Fatalf("默认配置 = %+v", cfg)
	}
	if err := (&Config{Master: "x", NodeID: "n", Key: []byte("bad")}).Normalize(); err == nil {
		t.Fatal("错误密钥长度应失败")
	}
}
