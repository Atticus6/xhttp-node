package tgproxy

import (
	"bytes"
	"encoding/hex"
	"testing"
)

func mustHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestCTRCipherVectors(t *testing.T) {
	head := mustHex(t, testVectorCTRHead)
	skey := mustHex(t, testVectorSecret)

	fwd, err := newCTRCipher(head, skey, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := hex.EncodeToString(fwd.crypt(head)); got != testVectorCTRFwd {
		t.Fatalf("正向 CTR = %s, want %s", got, testVectorCTRFwd)
	}
	rev, err := newCTRCipher(head, skey, true)
	if err != nil {
		t.Fatal(err)
	}
	if got := hex.EncodeToString(rev.crypt(head)); got != testVectorCTRRev {
		t.Fatalf("反向 CTR = %s, want %s", got, testVectorCTRRev)
	}
}

func TestCTRStreamingMatchesWhole(t *testing.T) {
	head := mustHex(t, testVectorCTRHead)
	skey := mustHex(t, testVectorSecret)
	data := make([]byte, 1000)
	for i := range data {
		data[i] = byte(i * 13)
	}
	whole, err := newCTRCipher(head, skey, false)
	if err != nil {
		t.Fatal(err)
	}
	want := whole.crypt(data)
	chunked, err := newCTRCipher(head, skey, false)
	if err != nil {
		t.Fatal(err)
	}
	var got []byte
	for _, n := range []int{1, 5, 7, 16, 31, 100, 840} {
		got = append(got, chunked.crypt(data[:n])...)
		data = data[n:]
	}
	if !bytes.Equal(got, want) {
		t.Fatal("分块加解密结果应与整块一致")
	}
}

func TestHeadWireAndReverseCipher(t *testing.T) {
	head := mustHex(t, testVectorCTRHead)
	wire, outCipher, err := headWire(head)
	if err != nil {
		t.Fatal(err)
	}
	if len(wire) != 64 {
		t.Fatalf("wire 长度 = %d", len(wire))
	}
	if !bytes.Equal(wire[:56], head[:56]) {
		t.Fatal("wire 前 56 字节应为明文")
	}
	// 上游视角：用同一个派生规则解密整块，后 8 字节应还原为假头尾部。
	upIn, err := newCTRCipher(wire, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	plain := upIn.crypt(wire)
	if !bytes.Equal(plain[56:], head[56:]) {
		t.Fatalf("wire 后 8 字节解密不一致: %x vs %x", plain[56:], head[56:])
	}
	// 上游下行方向加密，服务端 kIn 解密。
	upOut, err := newCTRCipher(wire, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	kIn, err := newCTRCipher(head, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	msg := []byte("hello telegram downstream payload")
	enc := upOut.crypt(msg)
	dec := kIn.crypt(enc)
	if !bytes.Equal(dec, msg) {
		t.Fatalf("下行解密 = %q", dec)
	}
	// headWire 返回的 cipher 应接续 64 字节之后的流。
	data := []byte("upstream packet")
	full, err := newCTRCipher(head, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	_ = full.crypt(head)
	want := full.crypt(data)
	if got := outCipher.crypt(data); !bytes.Equal(got, want) {
		t.Fatal("headWire 返回的 cipher 未正确接续")
	}
}
