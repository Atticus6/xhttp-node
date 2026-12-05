package link

import (
	"bytes"
	"errors"
	"io"
	"testing"
)

func TestFrameRoundTrip(t *testing.T) {
	cases := []Frame{
		{Type: TypeHello, Payload: []byte(`{"name":"hk-1"}`)},
		{Type: TypeData, Session: 42, Payload: bytes.Repeat([]byte("x"), MaxPayload)},
		{Type: TypePing},
	}
	for _, want := range cases {
		var buf bytes.Buffer
		if err := WriteFrame(&buf, want); err != nil {
			t.Fatal(err)
		}
		got, err := ReadFrame(&buf)
		if err != nil {
			t.Fatal(err)
		}
		if got.Type != want.Type || got.Session != want.Session || !bytes.Equal(got.Payload, want.Payload) {
			t.Fatalf("roundtrip = %+v，期望 %+v", got, want)
		}
	}
}

func TestFrameRejectsOversize(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteFrame(&buf, Frame{Type: TypeData, Payload: make([]byte, MaxPayload+1)}); err == nil {
		t.Fatal("超限 payload 应报错")
	}
}

func TestFrameRejectsTruncated(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteFrame(&buf, Frame{Type: TypeData, Session: 1, Payload: []byte("hello")}); err != nil {
		t.Fatal(err)
	}
	data := buf.Bytes()
	_, err := ReadFrame(bytes.NewReader(data[:len(data)-2]))
	if err == nil {
		t.Fatal("截断帧应报错")
	}
}

func TestPrefaceRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	if err := WritePreface(&buf, "n_test_01"); err != nil {
		t.Fatal(err)
	}
	id, err := ReadPreface(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if id != "n_test_01" {
		t.Fatalf("preface = %q", id)
	}
}

func TestPrefaceRejectsBadMagic(t *testing.T) {
	if _, err := ReadPreface(bytes.NewReader([]byte("BAD!!\x00\x01x"))); err == nil {
		t.Fatal("错误 magic 应报错")
	}
}

func TestReadFrameRejectsReservedBytes(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteFrame(&buf, Frame{Type: TypePing}); err != nil {
		t.Fatal(err)
	}
	data := buf.Bytes()
	data[14] = 1
	_, err := ReadFrame(bytes.NewReader(data))
	if err == nil {
		t.Fatal("保留字段非零应报错")
	}
}

func TestReadFrameRejectsHugeLength(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteFrame(&buf, Frame{Type: TypeData, Payload: []byte("x")}); err != nil {
		t.Fatal(err)
	}
	data := buf.Bytes()
	data[10], data[11], data[12], data[13] = 0x00, 0x10, 0x00, 0x01
	_, err := ReadFrame(bytes.NewReader(data))
	if err == nil || errors.Is(err, io.EOF) {
		t.Fatalf("超大长度应返回明确错误，得到 %v", err)
	}
}
