package dispatcher

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestSignature 使用独立实现生成的固定向量，验证签名绑定投递 ID、秒级时间戳和原始 JSON 字节。
func TestSignature(t *testing.T) {
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i)
	}
	const id = "12345678-abcd-4def-8abc-0123456789ab"
	const ts = "1797200000"
	const body = `{"name":"订单","n":1}`
	const expected = "v1=FV/gy5NpCIeqK8fOkgVEOB22LUV77P7DNAEEKTSWV5Q="
	if signature(key, id, ts, []byte(body)) != expected {
		t.Fatal("固定向量签名错误")
	}
	for _, changed := range [][3]string{{id + "0", ts, body}, {id, "1797200001", body}, {id, ts, body + " "}} {
		if signature(key, changed[0], changed[1], []byte(changed[2])) == expected {
			t.Fatal("签名未绑定全部输入")
		}
	}
}

// TestSignedRequest 使用本地接收端校验真实字节，历史投递保持无签名，错误长度的密钥不得触发网络请求。
func TestSignedRequest(t *testing.T) {
	key := make([]byte, 32)
	// 直接读取收到的正文，解析后重新编码会破坏原始字节校验。
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ts := r.Header.Get("X-Hooklane-Timestamp")
		sig := r.Header.Get("X-Hooklane-Signature")
		if r.URL.Path == "/legacy" {
			if ts != "" || sig != "" {
				t.Error("无密钥投递意外携带签名头")
			}
			return
		}
		if r.URL.Path != "/signed" {
			t.Error("密钥长度错误时仍发出请求")
			return
		}
		now := time.Now().Unix()
		sent, err := strconv.ParseInt(ts, 10, 64)
		if err != nil || sent > now || sent < now-5 {
			t.Error("未使用当前 Unix 秒级时间戳")
		}
		body, err := io.ReadAll(r.Body)
		if err != nil || strings.Contains(string(body), base64.StdEncoding.EncodeToString(key)) {
			t.Error("请求体读取失败或包含密钥")
		}
		mac := hmac.New(sha256.New, key)
		mac.Write([]byte("delivery-1." + ts + "."))
		mac.Write(body)
		if !hmac.Equal([]byte(sig), []byte("v1="+base64.StdEncoding.EncodeToString(mac.Sum(nil)))) {
			t.Error("签名与接收端取得的正文不符")
		}
	}))
	defer server.Close()
	d := localDispatcher(t, server, 2*time.Second)
	for _, path := range []string{"signed", "legacy", "invalid"} {
		req := eventRequest("http://example.com/" + path)
		if path == "signed" {
			req.SigningSecret = key
		}
		if path == "invalid" {
			req.SigningSecret = key[:16]
		}
		result := d.Send(t.Context(), req)
		if path == "invalid" {
			if result.ErrorKind != "signing_secret_unavailable" {
				t.Fatal("错误密钥未被拒绝")
			}
		} else if result.StatusCode != 200 {
			t.Fatal("本地投递失败")
		}
	}
}
