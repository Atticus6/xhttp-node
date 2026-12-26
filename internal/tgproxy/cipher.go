package tgproxy

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"errors"
	"sync"
)

// ctrCipher 是流式 AES-CTR 封装。
// WebCrypto 的 AES-CTR（counter length = 128）与 Go cipher.NewCTR 都是
// 16 字节大端计数器递增，因此可以直接逐块复用同一个 Stream 状态。
type ctrCipher struct {
	mu     sync.Mutex
	stream cipher.Stream
}

// newCTRCipher 按 MTProto 混淆头的派生规则创建 AES-CTR 流：
//   - mat = head[8:56]，reverse 为 true 时整体反转（服务端→客户端方向）；
//   - skey 非空时 key = SHA-256(mat[0:32] || skey)，否则 key = mat[0:32]；
//   - IV = mat[32:48]。
func newCTRCipher(head, skey []byte, reverse bool) (*ctrCipher, error) {
	if len(head) < 64 {
		return nil, errors.New("tgproxy: 混淆头不足 64 字节")
	}
	mat := append([]byte(nil), head[8:56]...)
	if reverse {
		for i, j := 0, len(mat)-1; i < j; i, j = i+1, j-1 {
			mat[i], mat[j] = mat[j], mat[i]
		}
	}
	var key []byte
	if len(skey) > 0 {
		h := sha256.New()
		h.Write(mat[:32])
		h.Write(skey)
		key = h.Sum(nil)
	} else {
		key = mat[:32]
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return &ctrCipher{stream: cipher.NewCTR(block, mat[32:48])}, nil
}

// crypt 用当前 CTR 流加密或解密一段数据，返回新切片并推进流状态。
func (c *ctrCipher) crypt(in []byte) []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]byte, len(in))
	c.stream.XORKeyStream(out, in)
	return out
}

// headWire 构造发给上游的 64 字节假头：
// 先按 cipher(head, nil, false) 加密整块，再把前 56 字节还原为明文，
// 后 8 字节保持密文；返回的 ctr 已推进 64 字节，继续用于后续上行加密。
func headWire(head []byte) ([]byte, *ctrCipher, error) {
	ctr, err := newCTRCipher(head, nil, false)
	if err != nil {
		return nil, nil, err
	}
	raw := ctr.crypt(head)
	copy(raw[:56], head[:56])
	return raw, ctr, nil
}
