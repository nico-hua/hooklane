package endpointsecrets

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
)

// newTestService 模拟进程从环境配置加载独立的随机主密钥。
func newTestService(t *testing.T) *Service {
	t.Helper()
	key := make([]byte, 32)
	rand.Read(key)
	s, err := NewService(base64.StdEncoding.EncodeToString(key))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// TestGenerateSecret 验证展示值编码、随机性、独立 nonce 及密文解密后恰好为展示值对应的字节。
func TestGenerateSecret(t *testing.T) {
	s := newTestService(t)
	id := pgtype.UUID{Valid: true}
	rand.Read(id.Bytes[:])
	first, ciphertext := s.generate(id)
	second, other := s.generate(id)
	if !strings.HasPrefix(first, "whsec_") || len(first) != 49 || first == second || len(ciphertext) != 60 || len(other) != 60 || bytes.Equal(ciphertext[:12], other[:12]) {
		t.Fatal("密钥或随机 nonce 生成不符合约定")
	}
	key, err := base64.RawURLEncoding.Strict().DecodeString(first[6:])
	if err != nil || len(key) != 32 || bytes.Contains(ciphertext, key) {
		t.Fatal("展示编码或密文格式不正确")
	}
	raw, err := s.Decrypt(&Snapshot{id, ciphertext})
	if err != nil || !bytes.Equal(key, raw) {
		t.Fatal("原始签名密钥未能正确还原")
	}
}

// TestRejectInvalidSnapshot 验证交换端点、更换主密钥、篡改 nonce 或密文、密文缺失时均不返回密钥。
func TestRejectInvalidSnapshot(t *testing.T) {
	s := newTestService(t)
	id := pgtype.UUID{Valid: true}
	_, ciphertext := s.generate(id)
	other := id
	other.Bytes[0]++
	wrongNonce, wrongTag := bytes.Clone(ciphertext), bytes.Clone(ciphertext)
	wrongNonce[0] ^= 1
	wrongTag[len(wrongTag)-1] ^= 1
	for _, tc := range []struct {
		s        *Service
		snapshot *Snapshot
	}{
		{newTestService(t), &Snapshot{id, ciphertext}},
		{s, &Snapshot{other, ciphertext}},
		{s, &Snapshot{id, wrongNonce}},
		{s, &Snapshot{id, wrongTag}},
		{s, &Snapshot{id, nil}},
		{s, nil},
	} {
		if raw, err := tc.s.Decrypt(tc.snapshot); err == nil || raw != nil {
			t.Fatal("密钥认证失败未被拒绝")
		}
	}
}
