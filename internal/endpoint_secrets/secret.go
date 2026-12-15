package endpointsecrets

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"

	"github.com/jackc/pgx/v5/pgtype"
)

const secretSize = 32

// NewService 校验独立主密钥并构建共享的 AES-256-GCM 加密器，不保留配置字符串。
func NewService(encoded string) (*Service, error) {
	key, err := base64.StdEncoding.Strict().DecodeString(encoded)
	defer clear(key)
	if err != nil || len(key) != 32 || base64.StdEncoding.EncodeToString(key) != encoded {
		return nil, errors.New("ENDPOINT_ENCRYPTION_KEY 必须为 32 字节随机主密钥的标准 Base64 编码")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	return &Service{aead: aead}, nil
}

// generate 只在创建时编码展示值。Seal 自动生成随机 nonce 并将其放在密文前，端点 UUID 的 16 字节作为 AAD。
func (s *Service) generate(id pgtype.UUID) (string, []byte) {
	raw := make([]byte, secretSize)
	defer clear(raw)
	rand.Read(raw)
	return "whsec_" + base64.RawURLEncoding.EncodeToString(raw), s.aead.Seal(nil, nil, raw, id.Bytes[:])
}

// Decrypt 只解密已绑定的投递快照。缺失或认证失败时统一拒绝签名，成功后由调用方清理原始密钥。
func (s *Service) Decrypt(snapshot *Snapshot) ([]byte, error) {
	if s == nil || s.aead == nil || snapshot == nil || !snapshot.endpointID.Valid || len(snapshot.ciphertext) != secretSize+s.aead.Overhead() {
		return nil, errUnavailable
	}
	raw, err := s.aead.Open(nil, nil, snapshot.ciphertext, snapshot.endpointID.Bytes[:])
	if err != nil {
		return nil, errUnavailable
	}
	return raw, nil
}
