//go:build integration

package tests

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hibiken/asynq"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nico-hua/hooklane/internal/dispatcher"
)

// readSigningKey 只在成功创建的响应中读取一次密钥，测试失败时不输出密钥或正文。
func readSigningKey(t *testing.T, r *httptest.ResponseRecorder) []byte {
	t.Helper()
	var item struct {
		SigningEnabled bool   `json:"signing_enabled"`
		Secret         string `json:"secret"`
	}
	if r.Code != 201 || r.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(r.Body.Bytes(), &item) != nil ||
		!item.SigningEnabled || !strings.HasPrefix(item.Secret, "whsec_") {
		t.Fatal("一次性响应缺少密钥、签名状态或禁止缓存头")
	}
	key, err := base64.RawURLEncoding.Strict().DecodeString(item.Secret[6:])
	if err != nil || len(key) != 32 {
		t.Fatal("密钥格式不正确")
	}
	return key
}

// endpointSecrets 验证密钥与端点原子创建、仅展示一次及历史端点的并发初始化。
func (f orgFixture) endpointSecrets(t *testing.T) {
	ctx := t.Context()
	owner, org, project := f.endpointProject(ctx, t, "endpoint-secret@example.com")
	path := endpointPath(org, project)
	if _, err := f.pool.Exec(ctx, "ALTER TABLE endpoint_secrets ADD CONSTRAINT fail_secret CHECK (false) NOT VALID"); err != nil {
		t.Fatal(err)
	}
	failed := f.call(ctx, "POST", path, owner.token, newEndpoint)
	if _, err := f.pool.Exec(ctx, "ALTER TABLE endpoint_secrets DROP CONSTRAINT fail_secret"); err != nil {
		t.Fatal(err)
	}
	expectOrgStatus(t, failed, 500, "internal_error")
	if strings.Contains(failed.Body.String(), "whsec_") || len(pageJSON[endpointView](t, f.call(ctx, "GET", path, owner.token, ""), 0)) != 0 {
		t.Fatal("密钥写入失败后仍保留端点或返回了密钥")
	}
	expectOrgStatus(t, f.call(ctx, "POST", path, owner.token, `{"name":"a","target_url":"https://example.org","secret":"client"}`), 400, "invalid_input")
	r := f.call(ctx, "POST", path, owner.token, newEndpoint)
	key := readSigningKey(t, r)
	id := createdID(t, r)
	detail := path + "/" + id
	var ciphertext []byte
	err := f.pool.QueryRow(ctx, `SELECT s.secret_ciphertext FROM endpoint_secrets s JOIN endpoints e ON e.id=s.endpoint_id
        WHERE e.id=$1 AND s.xmin=e.xmin`, id).Scan(&ciphertext)
	if err != nil || len(ciphertext) != 60 || bytes.Contains(ciphertext, key) || bytes.Contains(ciphertext, []byte("whsec_")) {
		t.Fatal("未在端点事务中保存加密密钥")
	}
	expectOrgStatus(t, f.call(ctx, "PATCH", detail, owner.token, `{"secret":"client"}`), 400, "invalid_input")
	expectOrgStatus(t, f.call(ctx, "POST", detail+"/secret", owner.token, ""), 409, "endpoint_secret_exists")
	type fields = map[string]json.RawMessage
	for _, row := range []fields{
		pageJSON[fields](t, f.call(ctx, "GET", path, owner.token, ""), 1)[0],
		orgJSON[fields](t, f.call(ctx, "GET", detail, owner.token, ""), 200),
		orgJSON[fields](t, f.call(ctx, "PATCH", detail, owner.token, `{"name":"已改名"}`), 200),
	} {
		if len(row) != 13 || string(row["max_concurrency"]) != "2" || string(row["circuit_breaker_enabled"]) != "false" ||
			string(row["rate_limit"]) != "0" || string(row["rate_limit_burst"]) != "0" ||
			string(row["signing_enabled"]) != "true" || row["secret"] != nil || row["secret_ciphertext"] != nil {
			t.Fatal("普通响应字段不符合公开契约")
		}
	}
	var unchanged bool
	err = f.pool.QueryRow(ctx, "SELECT secret_ciphertext=$2 FROM endpoint_secrets WHERE endpoint_id=$1", id, ciphertext).Scan(&unchanged)
	if err != nil || !unchanged {
		t.Fatal("修改端点后密钥发生变化")
	}
	var legacy string
	err = f.pool.QueryRow(ctx, `INSERT INTO endpoints(project_id,name,target_url) VALUES($1,'旧端点',$2) RETURNING id::text`, project, endpointURL).Scan(&legacy)
	if err != nil {
		t.Fatal(err)
	}
	old := path + "/" + legacy
	if orgJSON[endpointView](t, f.call(ctx, "GET", old, owner.token, ""), 200).SigningEnabled {
		t.Fatal("历史端点被误标为已签名")
	}
	init := old + "/secret"
	expectOrgStatus(t, f.call(ctx, "POST", init, owner.token, `{"secret":"client"}`), 400, "invalid_input")
	results := f.competingPosts(ctx, [2]string{init, init}, owner.token, "")
	winner := oneWinner(t, results, 201, "endpoint_secret_exists")
	if bytes.Equal(key, readSigningKey(t, results[winner])) || strings.Contains(results[1-winner].Body.String(), "whsec_") ||
		!orgJSON[endpointView](t, f.call(ctx, "GET", old, owner.token, ""), 200).SigningEnabled {
		t.Fatal("历史端点未正确完成唯一初始化")
	}
}

// TestSigningUpgrade 在隔离的旧表上重复执行增量 SQL，验证旧投递无签名和跨端点引用约束。
func TestSigningUpgrade(t *testing.T) {
	f := newOrgFixture(t)
	ctx := t.Context()
	script, err := os.ReadFile(filepath.Join("..", "sql", "schema", "endpoint_secrets.sql"))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := f.pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	_, err = conn.Exec(ctx, `CREATE SCHEMA old_signing; SET search_path TO old_signing;
        CREATE TABLE endpoints(id UUID PRIMARY KEY);
        CREATE TABLE event_deliveries(endpoint_id UUID NOT NULL REFERENCES endpoints(id));
        INSERT INTO endpoints VALUES(gen_random_uuid()),(gen_random_uuid());
        INSERT INTO event_deliveries SELECT id FROM endpoints LIMIT 1;`)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := conn.Exec(ctx, string(script)); err != nil {
			t.Fatal(err)
		}
	}
	var old bool
	if err := conn.QueryRow(ctx, "SELECT signing_secret_id IS NULL FROM event_deliveries").Scan(&old); err != nil || !old {
		t.Fatal("已有投递应保留空密钥引用")
	}
	_, err = conn.Exec(ctx, `INSERT INTO endpoint_secrets(endpoint_id,secret_ciphertext)
        SELECT id, decode('00','hex') FROM endpoints WHERE id NOT IN (SELECT endpoint_id FROM event_deliveries);
        UPDATE event_deliveries SET signing_secret_id=(SELECT id FROM endpoint_secrets)`)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23503" || pgErr.ConstraintName != "event_deliveries_endpoint_secret_fkey" {
		t.Fatal("复合外键未拒绝跨端点密钥")
	}
}

// TestSigningSnapshots 旧投递不追溯签名，新投递的密文损坏时必须持久化终态，禁止发送或重新调度。
func TestSigningSnapshots(t *testing.T) {
	c := newConsumerFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	c.webhookTarget(ctx, t, "http://93.184.216.34/legacy")
	var id string
	// 只在此测试独占的容器中模拟升级前没有密钥的端点。
	if err := c.pool.QueryRow(ctx, "DELETE FROM endpoint_secrets RETURNING endpoint_id::text").Scan(&id); err != nil {
		t.Fatal(err)
	}
	old := c.createTask(ctx, t, "unsigned")
	readSigningKey(t, c.call(ctx, "POST", c.base+"/endpoints/"+id+"/secret", c.owner.token, ""))
	c.webhookTarget(ctx, t, "http://93.184.216.34/signed")
	broken := c.createTask(ctx, t, "broken")
	tag, err := c.pool.Exec(ctx, `UPDATE endpoint_secrets SET secret_ciphertext=set_byte(secret_ciphertext,0,get_byte(secret_ciphertext,0)#1)
        WHERE id=(SELECT signing_secret_id FROM event_deliveries d JOIN outbox_events o ON o.delivery_id=d.id WHERE o.id=$1)`, broken)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatal("新投递缺少密钥快照")
	}
	if n, err := c.relay.RunOnce(ctx); err != nil || n != 2 {
		t.Fatalf("发布数量 %d，错误 %v", n, err)
	}
	var calls atomic.Int32
	// 仅允许旧任务到达测试端点。
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/legacy" || r.Header.Get("X-Hooklane-Signature") != "" || r.Header.Get("X-Hooklane-Timestamp") != "" {
			t.Error("历史快照被篡改或解密失败后仍发出请求")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(local.Close)
	c.startWebhookConsumer(t, dispatcher.NewForTest(2*time.Second, 64, local.Listener.Addr().String()))
	c.waitConsumerTask(ctx, t, old, asynq.TaskStateCompleted)
	c.waitConsumerTask(ctx, t, broken, asynq.TaskStateCompleted)
	c.checkWebhookResult(ctx, t, old, "succeeded", "", 204)
	c.checkWebhookResult(ctx, t, broken, "failed", "signing_secret_unavailable", 0)
	if n, err := c.newRecovery(t, 50).RecoverProcessing(ctx); err != nil || n != 0 || calls.Load() != 1 {
		t.Fatal("解密失败应终止且不能重复调度")
	}
}
