package tgproxy

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func TestFrameRoundTrip(t *testing.T) {
	payload := []byte("data")
	f, err := encFrame(frameData, 0x123456, payload)
	if err != nil {
		t.Fatal(err)
	}
	frames, err := splitFrames(append(append([]byte(nil), f...), mustFrame(t, frameOpen, 0x123456, nil)...))
	if err != nil {
		t.Fatal(err)
	}
	if len(frames) != 2 {
		t.Fatalf("帧数 = %d", len(frames))
	}
	if frames[0].typ != frameData || frames[0].sid != 0x123456 || !bytes.Equal(frames[0].payload, payload) {
		t.Fatalf("第一帧解析错误: %+v", frames[0])
	}
	if frames[1].typ != frameOpen || len(frames[1].payload) != 0 {
		t.Fatalf("第二帧解析错误: %+v", frames[1])
	}
}

func mustFrame(t *testing.T, typ byte, sid uint32, payload []byte) []byte {
	t.Helper()
	b, err := encFrame(typ, sid, payload)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestEncFrameErrors(t *testing.T) {
	if _, err := encFrame(9, 1, nil); err == nil {
		t.Fatal("非法类型应报错")
	}
	if _, err := encFrame(frameData, 0x1000000, nil); err == nil {
		t.Fatal("sid 越界应报错")
	}
	if _, err := encFrame(frameData, 1, make([]byte, maxFramePayload+1)); err == nil {
		t.Fatal("payload 过大应报错")
	}
}

func TestSplitFramesErrors(t *testing.T) {
	good := mustFrame(t, frameData, 1, []byte("x"))
	cases := map[string][]byte{
		"空消息":       nil,
		"帧头不足":      {1, 0, 0},
		"长度不足":      good[:len(good)-1],
		"非法类型":      {9, 0, 0, 1, 0, 0, 0, 0},
		"空数据帧":      {frameData, 0, 0, 1, 0, 0, 0, 0},
		"超限消息":      make([]byte, maxClientMessageBytes+1),
		"超大payload": append([]byte{frameData, 0, 0, 1, 0x01, 0x00, 0x00, 0x00}, make([]byte, 10)...),
	}
	for name, b := range cases {
		if _, err := splitFrames(b); err == nil {
			t.Fatalf("%s 应报错", name)
		}
	}
}

func TestCheckFrame(t *testing.T) {
	if _, err := checkFrame(frame{typ: frameOpen}); err != nil {
		t.Fatal(err)
	}
	if _, err := checkFrame(frame{typ: frameClose, payload: []byte{1}}); err == nil {
		t.Fatal("close 帧带数据应报错")
	}
	if _, err := checkFrame(frame{typ: frameData}); err == nil {
		t.Fatal("空数据帧应报错")
	}
	if _, err := checkFrame(frame{typ: frameData, payload: []byte{1}}); err != nil {
		t.Fatal(err)
	}
	delta := make([]byte, 4)
	binary.BigEndian.PutUint32(delta, 42)
	got, err := checkFrame(frame{typ: frameWindow, payload: delta})
	if err != nil || got != 42 {
		t.Fatalf("窗口增量 = %d, %v", got, err)
	}
	zero := make([]byte, 4)
	if _, err := checkFrame(frame{typ: frameWindow, payload: zero}); err == nil {
		t.Fatal("零窗口增量应报错")
	}
	if _, err := checkFrame(frame{typ: frameWindow, payload: []byte{1, 2}}); err == nil {
		t.Fatal("窗口帧长度错误应报错")
	}
}
