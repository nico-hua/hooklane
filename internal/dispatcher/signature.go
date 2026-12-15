package dispatcher

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
)

// signature 使用原始密钥和实际发送的 JSON 字节计算 v1 签名，不重新编码业务正文。
func signature(secret []byte, deliveryID, timestamp string, body []byte) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(deliveryID + "." + timestamp + "."))
	mac.Write(body)
	return "v1=" + base64.StdEncoding.EncodeToString(mac.Sum(nil))
}
