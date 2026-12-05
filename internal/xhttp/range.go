package xhttp

import (
	"fmt"
	mrand "math/rand/v2"
	"strconv"
)

// IntRange 表示一个闭区间 [From, To]，用于配置 padding 长度、POST 大小等。
// 所有值都直接在代码中构造，不涉及任何配置文件解析。
type IntRange struct {
	From int32
	To   int32
}

func (r IntRange) String() string {
	if r.From == r.To {
		return strconv.Itoa(int(r.From))
	}
	return fmt.Sprintf("%d-%d", r.From, r.To)
}

func (r *IntRange) ensureOrder() {
	if r.From > r.To {
		r.From, r.To = r.To, r.From
	}
}

// random 在区间内均匀随机取值（闭区间）。
func (r *IntRange) random() int32 {
	if r == nil {
		return 0
	}
	if r.To <= r.From {
		return r.From
	}
	return r.From + int32(mrand.Int64N(int64(r.To-r.From)+1))
}
