// Package endpointsecrets 负责端点签名密钥的一次性生成、密文保存和按投递快照读取。
package endpointsecrets

import (
	"context"
	"crypto/cipher"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/nico-hua/hooklane/internal/endpoint_secrets/repo"
)

// ErrExists 表示端点已有签名密钥，首次初始化接口不能覆盖它。
var ErrExists = errors.New("端点已启用签名")

var errUnavailable = errors.New("端点签名密钥不可用")

// Service 供 API 和消费者分别使用同一主密钥构建。
type Service struct {
	aead cipher.AEAD
}

// Create 由端点服务在校验权限后的事务中调用，只有事务提交成功才能向创建者展示密钥。
func (s *Service) Create(ctx context.Context, tx pgx.Tx, endpointID pgtype.UUID) (string, error) {
	display, ciphertext := s.generate(endpointID)
	n, err := repo.New(tx).CreateEndpointSecret(ctx, repo.CreateEndpointSecretParams{EndpointID: endpointID, SecretCiphertext: ciphertext})
	if err != nil {
		return "", err
	}
	if n != 1 {
		return "", ErrExists
	}
	return display, nil
}

// Snapshot 仅在投递执行器内部传递密文和绑定的端点，字段不参与 JSON 序列化。
type Snapshot struct {
	endpointID pgtype.UUID
	ciphertext []byte
}

// LoadSnapshot 在准备尝试的事务内按端点和引用双重限定查询。只有历史空引用表示无需签名。
// 缺行保留非空快照，交给执行器记录确定性失败。数据库故障则中断事务。
func LoadSnapshot(ctx context.Context, tx pgx.Tx, endpointID, secretID pgtype.UUID) (*Snapshot, error) {
	if !secretID.Valid {
		return nil, nil
	}
	data, err := repo.New(tx).GetEndpointSecret(ctx, repo.GetEndpointSecretParams{EndpointID: endpointID, ID: secretID})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	return &Snapshot{endpointID: endpointID, ciphertext: data}, nil
}
