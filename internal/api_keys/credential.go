package apikeys

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/nico-hua/hooklane/internal/api_keys/repo"
)

// ErrInvalidKey 对缺失、伪造、已过期和已撤销的密钥统一返回同一错误。
var ErrInvalidKey = errors.New("API Key 无效")

const (
	marker     = "hlk_"
	prefixSize = 12
	secretSize = 32
)

// generateKey 分别生成公开的查询前缀和随机秘密，均使用无填充的 URL 安全编码。
func generateKey() (string, string, error) {
	var data [prefixSize + secretSize]byte
	if _, err := rand.Read(data[:]); err != nil {
		return "", "", err
	}
	prefix := marker + base64.RawURLEncoding.EncodeToString(data[:prefixSize])
	return prefix, prefix + "." + base64.RawURLEncoding.EncodeToString(data[prefixSize:]), nil
}

// digest 计算完整密钥的 SHA-256 摘要，包括标记、前缀和分隔符。
func digest(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// parsePrefix 校验两段编码的长度、字母表和末尾填充位，只返回用于查询的公开部分。
func parsePrefix(raw string) (string, bool) {
	prefix, secret, ok := strings.Cut(raw, ".")
	encoding := base64.RawURLEncoding.Strict()
	if !ok || !strings.HasPrefix(prefix, marker) || len(prefix) != len(marker)+encoding.EncodedLen(prefixSize) ||
		len(secret) != encoding.EncodedLen(secretSize) || strings.ContainsAny(raw, "\r\n") {
		return "", false
	}
	if _, err := encoding.DecodeString(prefix[len(marker):]); err != nil {
		return "", false
	}
	if _, err := encoding.DecodeString(secret); err != nil {
		return "", false
	}
	return prefix, true
}

// Identity 是已验证的项目密钥身份，不携带明文、摘要或用户身份。
type Identity struct {
	keyID, projectID pgtype.UUID
}

// ProjectID 返回密钥所属的唯一项目，外部请求不能改变这个范围。
func (i Identity) ProjectID() pgtype.UUID {
	return i.projectID
}

// authenticate 按公开前缀查找凭据，恒定时间比较摘要后检查当前有效性。
func (s *Service) authenticate(ctx context.Context, raw string) (Identity, error) {
	prefix, ok := parsePrefix(raw)
	if !ok {
		return Identity{}, ErrInvalidKey
	}
	row, err := repo.New(s.pool).GetCredential(ctx, prefix)
	if errors.Is(err, pgx.ErrNoRows) {
		return Identity{}, ErrInvalidKey
	}
	if err != nil {
		return Identity{}, err
	}
	if subtle.ConstantTimeCompare([]byte(digest(raw)), []byte(row.KeyHash)) != 1 || !row.Active {
		return Identity{}, ErrInvalidKey
	}
	return Identity{keyID: row.ID, projectID: row.ProjectID}, nil
}

// AuthorizeEvent 在事件事务内重新校验密钥与项目，持有共享行锁直到提交或回滚。
func (i Identity) AuthorizeEvent(ctx context.Context, tx pgx.Tx) error {
	_, err := repo.New(tx).LockKeyForEvent(ctx, repo.LockKeyForEventParams{ID: i.keyID, ProjectID: i.projectID})
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrInvalidKey
	}
	return err
}
