package tgproxy

// 本文件由参考 JS 实现（WebCrypto / node:crypto）交叉计算生成，用于校验协议兼容性。

const (
	testVectorSecret   = "00112233445566778899aabbccddeeff"
	testVectorSeed     = "e51f3db3e8e6433a836770b07b0b2ef0d502c557ddf05a81182c69088f2dedcd"
	testVectorHost     = "example.com"
	testVectorBridge   = "7dkw1nZfXfNjrLLCiQTHO8uplXu5asE1jj1Jf43M7DQ"
	testVectorDDSecret = "dd00112233445566778899aabbccddeeff"
	testVectorDDBridge = "ruSEpJUBlki9oZ9JbzdsxZzhOMfabV-lmWoON0lPp44"
	testVectorToken    = "ZVPxZAABAgMEBQYHCAkKC76TtdHC4TAmSv5WtJE5UUw"
	testVectorCTRHead  = "030a11181f262d343b424950575e656c737a81888f969da4abb2b9c0c7ced5dce3eaf1f8ff060d141b222930373e454c535a61686f767d84dddddddd0200b5bc"
	testVectorCTRFwd   = "2eef7fece1ae78a40da6908722c9faf17bc092de83f14352fb5009a225ac852c952974ba5d88a4408131c56cba22a2e9cd9ce77f3ddbf85c8246bbf8b3fc398f"
	testVectorCTRRev   = "ea2d7ef4a4920bd45f82efa4f90d60e7c36a30750c340ae5ce781709d22769852a766d35df7b6deffd5388c42dea2d8c65109b689e3e56c411d8d8f4c5117ce2"
)
