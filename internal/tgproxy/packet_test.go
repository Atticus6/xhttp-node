package tgproxy

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func TestParseHead(t *testing.T) {
	head := make([]byte, 64)
	binary.LittleEndian.PutUint32(head[56:60], 0xefefefef)
	dc := int16(-3)
	binary.LittleEndian.PutUint16(head[60:62], uint16(dc))
	mode, target, media, err := parseHead(head)
	if err != nil || mode != 0xef || target != 2 || !media {
		t.Fatalf("parseHead = %x %d %v %v", mode, target, media, err)
	}
	binary.LittleEndian.PutUint32(head[56:60], 0x12345678)
	if _, _, _, err := parseHead(head); err == nil {
		t.Fatal("非法标签应报错")
	}
	binary.LittleEndian.PutUint32(head[56:60], 0xdddddddd)
	binary.LittleEndian.PutUint16(head[60:62], 6)
	if _, _, _, err := parseHead(head); err == nil {
		t.Fatal("DC 越界应报错")
	}
	if _, _, _, err := parseHead(head[:10]); err == nil {
		t.Fatal("短头应报错")
	}
}

func TestMakeHead(t *testing.T) {
	head := makeHead(0xdd, 1, true)
	if head[0] == 0xef {
		t.Fatal("首字节不能是 0xef")
	}
	if !bytes.Equal(head[56:60], []byte{0xdd, 0xdd, 0xdd, 0xdd}) {
		t.Fatal("mode 填充错误")
	}
	if int16(binary.LittleEndian.Uint16(head[60:62])) != -2 {
		t.Fatal("DC 填充错误")
	}
	if string(head[:4]) == "HEAD" || string(head[:4]) == "POST" || string(head[:4]) == "GET " || string(head[:4]) == "OPTI" {
		t.Fatal("不能生成 HTTP 方法前缀")
	}
	mode, target, media, err := parseHead(head)
	if err != nil || mode != 0xdd || target != 1 || !media {
		t.Fatalf("生成的假头无法解析: %x %d %v %v", mode, target, media, err)
	}
}

func TestPacketParserEF(t *testing.T) {
	p := &packetParser{mode: 0xef}
	// 单字节头：words=2 → payload 8 字节
	pkt1 := append([]byte{2}, bytes.Repeat([]byte{1}, 8)...)
	// 扩展头：0x7f + 3 字节 words=1 → payload 4 字节
	pkt2 := append([]byte{0x7f, 1, 0, 0}, bytes.Repeat([]byte{2}, 4)...)
	stream := append(append([]byte(nil), pkt1...), pkt2...)
	stream = append(stream, 0x7f) // 不完整的扩展头
	got, err := p.push(stream)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("切出 %d 个包", len(got))
	}
	if !bytes.Equal(got[0], pkt1) || !bytes.Equal(got[1], pkt2) {
		t.Fatal("数据包内容不一致")
	}
	if len(p.tail) != 1 {
		t.Fatalf("残留 = %x", p.tail)
	}
	// 补齐扩展头剩余部分
	rest := append([]byte{1, 0, 0}, bytes.Repeat([]byte{3}, 4)...)
	got, err = p.push(rest)
	if err != nil || len(got) != 1 {
		t.Fatalf("补齐后切包 = %d, %v", len(got), err)
	}
	// 非法长度 0
	if _, err := (&packetParser{mode: 0xef}).push([]byte{0}); err == nil {
		t.Fatal("0 长度包应报错")
	}
}

func TestPacketParserDD(t *testing.T) {
	for _, mode := range []byte{0xdd, 0xee} {
		p := &packetParser{mode: mode}
		payload := []byte("hello")
		hdr := make([]byte, 4)
		binary.LittleEndian.PutUint32(hdr, uint32(len(payload)))
		pkt := append(hdr, payload...)
		got, err := p.push(append(pkt[:2:2], pkt[2:]...))
		if err != nil || len(got) != 1 || !bytes.Equal(got[0], pkt) {
			t.Fatalf("mode %x 切包失败: %v", mode, err)
		}
		big := make([]byte, 4)
		binary.LittleEndian.PutUint32(big, maxPacketPayload+1)
		if _, err := (&packetParser{mode: mode}).push(big); err == nil {
			t.Fatal("超长包应报错")
		}
		zero := make([]byte, 4)
		if _, err := (&packetParser{mode: mode}).push(zero); err == nil {
			t.Fatal("零长度包应报错")
		}
	}
}
