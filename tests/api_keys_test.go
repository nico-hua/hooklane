//go:build integration

package tests

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	externalEvents = "/v1/events"
	newAPIKey      = `{"name":"order-service","expires_at":null}`
)

// apiKeyView 与列表公开字段一致，严格解码时拒绝密钥明文或摘要。
type apiKeyView struct {
	ID        string     `json:"id"`
	ProjectID string     `json:"project_id"`
	Name      string     `json:"name"`
	Prefix    string     `json:"key_prefix"`
	Status    string     `json:"status"`
	ExpiresAt *time.Time `json:"expires_at"`
	RevokedAt *time.Time `json:"revoked_at"`
	CreatedAt time.Time  `json:"created_at"`
}

// keyStatus 只报告状态码，即使权限校验回归，也不能把意外签发的凭据写入测试日志。
func keyStatus(t *testing.T, rec *httptest.ResponseRecorder, want int) {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("密钥请求返回 %d，期望 %d", rec.Code, want)
	}
	if want == 204 && rec.Body.Len() != 0 {
		t.Fatal("撤销成功的响应应为空")
	}
	if want >= 400 && rec.Header().Get("X-Total-Count") != "" {
		t.Fatal("错误响应泄露了密钥数量")
	}
}

// issueKey 经生产路由创建密钥，校验格式及存储内容，只有调用方保留本次返回的明文。
func (f orgFixture) issueKey(ctx context.Context, t *testing.T, base string, owner orgAccount, body string) (apiKeyView, string) {
	t.Helper()
	rec := f.call(ctx, "POST", base+"/api-keys", owner.token, body)
	keyStatus(t, rec, 201)
	var created struct {
		apiKeyView
		Key string `json:"key"`
	}
	decoder := json.NewDecoder(rec.Body)
	decoder.DisallowUnknownFields()
	if decoder.Decode(&created) != nil || created.Status != "active" || created.CreatedAt.IsZero() || created.RevokedAt != nil ||
		created.ID == "" || !strings.HasSuffix(base, "/"+created.ProjectID) || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("密钥创建响应字段、状态或缓存策略不符合约定")
	}
	prefix, secret, ok := strings.Cut(created.Key, ".")
	encoding := base64.RawURLEncoding.Strict()
	prefixBytes, err1 := encoding.DecodeString(strings.TrimPrefix(prefix, "hlk_"))
	secretBytes, err2 := encoding.DecodeString(secret)
	if !ok || prefix != created.Prefix || !strings.HasPrefix(prefix, "hlk_") || err1 != nil || len(prefixBytes) != 12 || err2 != nil || len(secretBytes) != 32 {
		t.Fatal("密钥前缀、随机段长度或编码格式错误")
	}
	var row, digest, creator, storedPrefix string
	err := f.pool.QueryRow(ctx, `SELECT to_jsonb(k)::text,key_hash,created_by::text,key_prefix FROM api_keys k
        WHERE id=$1 AND project_id=$2`, created.ID, created.ProjectID).Scan(&row, &digest, &creator, &storedPrefix)
	sum := sha256.Sum256([]byte(created.Key))
	if err != nil || strings.Contains(row, secret) || digest != hex.EncodeToString(sum[:]) || creator != owner.id || storedPrefix != prefix {
		t.Fatal("密钥存储未正确绑定创建者、项目前缀和完整密钥摘要，或持久化了明文")
	}
	return created.apiKeyView, created.Key
}

// listKeys 验证分页总数和响应字段白名单，不输出任何密钥内容。
func (f orgFixture) listKeys(ctx context.Context, t *testing.T, path, token string, total int) []apiKeyView {
	t.Helper()
	rec := f.call(ctx, "GET", path, token, "")
	keyStatus(t, rec, 200)
	var rows []apiKeyView
	decoder := json.NewDecoder(rec.Body)
	decoder.DisallowUnknownFields()
	if decoder.Decode(&rows) != nil || rows == nil || rec.Header().Get("X-Total-Count") != strconv.Itoa(total) {
		t.Fatal("密钥列表含非公开字段或分页总数不正确")
	}
	return rows
}

// rejectedKey 验证所有无效密钥共享同一个认证失败响应。
func rejectedKey(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	keyStatus(t, rec, 401)
	var failure struct{ Code string }
	if json.Unmarshal(rec.Body.Bytes(), &failure) != nil || failure.Code != "invalid_api_key" {
		t.Fatal("密钥认证失败没有返回统一错误码")
	}
}

// apiKeyLifecycle 检查创建校验、时间状态、列表分页和重复撤销，使用数据库时间而非等待自然过期。
func (f orgFixture) apiKeyLifecycle(t *testing.T) {
	ctx := t.Context()
	owner, org, project := f.endpointProject(ctx, t, "key-life@example.com")
	base := projectBase(org, project)
	path := base + "/api-keys"
	for _, body := range []string{
		`{}`, `{"name":"　 "}`, `{"name":"` + strings.Repeat("钥", 101) + `"}`,
		`{"name":"bad","expires_at":"昨天"}`, `{"name":"old","expires_at":"2000-01-01T00:00:00Z"}`,
		`{"name":"bad","created_by":"` + owner.id + `"}`,
	} {
		keyStatus(t, f.call(ctx, "POST", path, owner.token, body), 400)
	}
	if len(f.listKeys(ctx, t, path, owner.token, 0)) != 0 {
		t.Fatal("非法请求留下了密钥")
	}
	permanent, token := f.issueKey(ctx, t, base, owner, newAPIKey)
	until := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	expiring, temporary := f.issueKey(ctx, t, base, owner, `{"name":"定时任务","expires_at":"`+until.Format(time.RFC3339)+`"}`)
	if permanent.Name != "order-service" || permanent.ExpiresAt != nil || expiring.ExpiresAt == nil || !expiring.ExpiresAt.Equal(until) || permanent.Prefix == expiring.Prefix {
		t.Fatal("密钥名称、有效期或前缀不正确")
	}
	for i, want := range []apiKeyView{expiring, permanent} {
		rows := f.listKeys(ctx, t, path+"?limit=1&offset="+strconv.Itoa(i), owner.token, 2)
		if len(rows) != 1 || rows[0].ID != want.ID || rows[0].Prefix != want.Prefix || rows[0].Name != want.Name || rows[0].Status != "active" {
			t.Fatal("列表分页未返回预期的有效密钥")
		}
	}
	if _, err := f.pool.Exec(ctx, `UPDATE api_keys SET created_at=now()-interval '2 days', expires_at=now()-interval '1 day' WHERE id=$1`, expiring.ID); err != nil {
		t.Fatal("无法设置密钥到期场景")
	}
	rows := f.listKeys(ctx, t, path, owner.token, 2)
	if len(rows) != 2 || rows[1].ID != expiring.ID || rows[1].Status != "expired" || rows[1].RevokedAt != nil {
		t.Fatal("过期状态未随时间生效")
	}
	sender := f.withIdempotencyKey("after-expiry")
	rejectedKey(t, sender.call(ctx, "POST", externalEvents, temporary, paidEvent))
	for _, id := range []string{permanent.ID, expiring.ID} {
		keyStatus(t, f.call(ctx, "POST", path+"/"+id+"/revoke", owner.token, ""), 204)
	}
	rejectedKey(t, sender.call(ctx, "POST", externalEvents, token, paidEvent))
	rows = f.listKeys(ctx, t, path, owner.token, 2)
	if len(rows) != 2 || rows[0].Status != "revoked" || rows[1].Status != "revoked" || rows[0].RevokedAt == nil || rows[1].RevokedAt == nil {
		t.Fatal("撤销后需要保留记录，撤销状态优先于过期")
	}
	keyStatus(t, f.call(ctx, "POST", path+"/"+permanent.ID+"/revoke", owner.token, ""), 204)
	again := f.listKeys(ctx, t, path, owner.token, 2)
	if len(again) != 2 || again[0].RevokedAt == nil || !again[0].RevokedAt.Equal(*rows[0].RevokedAt) {
		t.Fatal("重复撤销改变了首次撤销时间")
	}
	if len(pageJSON[eventSummary](t, f.call(ctx, "GET", base+"/events", owner.token, ""), 0)) != 0 {
		t.Fatal("失效密钥不应生成事件")
	}
}

// apiKeyScope 对管理接口逐项验证人员权限、密钥所属项目和访问凭据类型。
func (f orgFixture) apiKeyScope(t *testing.T) {
	ctx := t.Context()
	owner, org, project := f.endpointProject(ctx, t, "key-owner@example.com")
	other, otherOrg, otherProject := f.endpointProject(ctx, t, "key-other@example.com")
	member := f.account(ctx, t, "key-member@example.com")
	if _, err := f.pool.Exec(ctx, `INSERT INTO organisation_members(organisation_id,user_id,role_type) VALUES($1,$2,'member')`, org, member.id); err != nil {
		t.Fatal(err)
	}
	sibling := createdID(t, f.call(ctx, "POST", orgPath+"/"+org+"/projects", owner.token, `{"name":"第二个项目"}`))
	base := projectBase(org, project)
	path := base + "/api-keys"
	key, token := f.issueKey(ctx, t, base, owner, newAPIKey)
	revoke := "/" + key.ID + "/revoke"
	for _, op := range []struct{ method, suffix, body string }{
		{"GET", "", ""}, {"POST", "", newAPIKey}, {"POST", revoke, ""},
	} {
		url := path + op.suffix
		keyStatus(t, f.call(ctx, op.method, url, "", op.body), 401)
		keyStatus(t, f.call(ctx, op.method, url, token, op.body), 401)
		keyStatus(t, f.call(ctx, op.method, url, member.token, op.body), 403)
		keyStatus(t, f.call(ctx, op.method, url, other.token, op.body), 404)
		wrongBase := projectBase(org, otherProject) + "/api-keys"
		keyStatus(t, f.call(ctx, op.method, wrongBase+op.suffix, owner.token, op.body), 404)
	}
	for _, tc := range []struct{ path, ownerToken string }{
		{projectBase(org, sibling), owner.token}, {projectBase(otherOrg, otherProject), other.token},
	} {
		otherPath := tc.path + "/api-keys"
		if len(f.listKeys(ctx, t, otherPath, tc.ownerToken, 0)) != 0 {
			t.Fatal("跨项目读取到了密钥")
		}
		keyStatus(t, f.call(ctx, "POST", otherPath+revoke, tc.ownerToken, ""), 404)
	}
	keyStatus(t, f.call(ctx, "POST", path+"/bad/revoke", owner.token, ""), 400)
	keyStatus(t, f.call(ctx, "GET", path+"?limit=0", owner.token, ""), 400)
	keyStatus(t, f.call(ctx, "GET", "/v1/auth/me", token, ""), 401)
	keyStatus(t, f.call(ctx, "GET", base+"/events", token, ""), 401)
	sender := f.withIdempotencyKey("scope")
	keyStatus(t, sender.call(ctx, "POST", base+"/events", token, paidEvent), 401)
	rows := f.listKeys(ctx, t, path, owner.token, 1)
	if len(rows) != 1 || rows[0].ID != key.ID || rows[0].Status != "active" {
		t.Fatal("越权请求修改了原密钥")
	}
}

// apiKeyEvents 验证外部入口的认证、输入限制、订阅路由以及同项目两把密钥和 JWT 共用的幂等约束。
func (f orgFixture) apiKeyEvents(t *testing.T) {
	ctx := t.Context()
	f.router = newTestRouter(t, f.pool, f.key, f.secrets)
	owner, org, project := f.endpointProject(ctx, t, "key-events@example.com")
	base := projectBase(org, project)
	sibling := createdID(t, f.call(ctx, "POST", orgPath+"/"+org+"/projects", owner.token, `{"name":"兄弟项目"}`))
	first, token := f.issueKey(ctx, t, base, owner, newAPIKey)
	_, second := f.issueKey(ctx, t, base, owner, `{"name":"billing"}`)
	_, other := f.issueKey(ctx, t, projectBase(org, sibling), owner, newAPIKey)
	endpoint, sub := f.subscribedEndpoint(ctx, t, base, owner.token, newEndpoint, `{"event_types":["order.paid"]}`)
	sender := f.withIdempotencyKey("shared")
	_, secret, _ := strings.Cut(second, ".")
	for _, invalid := range []string{"", owner.token, "bad", first.Prefix, first.Prefix + "." + secret, "hlk_" + strings.Repeat("A", 16) + "." + secret} {
		rejectedKey(t, sender.call(ctx, "POST", externalEvents, invalid, paidEvent))
	}
	keyStatus(t, f.call(ctx, "POST", externalEvents, token, paidEvent), 400)
	keyStatus(t, sender.call(ctx, "POST", externalEvents+"?project_id="+sibling, token, paidEvent), 400)
	for _, body := range []string{
		`{"event_type":"x","data":[] }`, `{"event_type":"*","data":{}}`,
		`{"event_type":"order.paid","data":{},"project_id":"` + sibling + `"}`,
	} {
		keyStatus(t, sender.call(ctx, "POST", externalEvents, token, body), 400)
	}
	maxBody := paidEvent + strings.Repeat(" ", (1<<20)-len(paidEvent))
	keyStatus(t, sender.call(ctx, "POST", externalEvents, token, maxBody+" "), 413)
	event := eventResponse(t, sender.call(ctx, "POST", externalEvents, token, maxBody), 202)
	if event.ProjectID != project || event.MatchedCount != 1 {
		t.Fatal("外部入口未在密钥项目内匹配订阅")
	}
	tasks := f.initialOutbox(ctx, t, event)
	for _, tc := range []struct{ url, credential string }{
		{externalEvents, token}, {externalEvents, second}, {base + "/events", owner.token},
	} {
		if replay := eventResponse(t, sender.call(ctx, "POST", tc.url, tc.credential, paidEvent), 200); replay != event {
			t.Fatal("相同项目的重放未复用原事件")
		}
		expectOrgStatus(t, sender.call(ctx, "POST", tc.url, tc.credential, `{"event_type":"order.paid","data":{"new":true}}`), 409, "idempotency_conflict")
	}
	different := eventResponse(t, sender.call(ctx, "POST", externalEvents, other, paidEvent), 202)
	if different.ProjectID != sibling || different.ID == event.ID || different.MatchedCount != 0 {
		t.Fatal("不同项目复用了其他项目的事件或订阅")
	}
	f.initialOutbox(ctx, t, different)
	if !slices.Equal(tasks, f.initialOutbox(ctx, t, event)) {
		t.Fatal("切换 API Key 和 JWT 重放时改变了原事件的任务")
	}
	deliveries := pageJSON[deliveryView](t, f.call(ctx, "GET", base+"/events/"+event.ID+"/deliveries", owner.token, ""), 1)
	if len(deliveries) != 1 || deliveries[0].EndpointID != endpoint || deliveries[0].SubscriptionID != sub ||
		deliveries[0].Status != "pending" || deliveries[0].TargetURL != endpointURL {
		t.Fatal("外部事件未保留唯一且正确的投递记录")
	}
	keyStatus(t, f.call(ctx, "POST", base+"/api-keys/"+first.ID+"/revoke", owner.token, ""), 204)
	rejectedKey(t, sender.call(ctx, "POST", externalEvents, token, paidEvent))
	eventResponse(t, sender.call(ctx, "POST", externalEvents, second, paidEvent), 200)
	// 两个项目各产生一个事件，两个密钥和 JWT 共重放四次，冲突和被拒的请求均排除。
	f.expectEventMetrics(t, 2, 4)
}

// blockedBackend 按 PostgreSQL 的实际锁等待关系定位后继事务，不用固定延时猜测执行进度。
func (f orgFixture) blockedBackend(ctx context.Context, t *testing.T, blocker int32) int32 {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		var pid int32
		err := f.pool.QueryRow(ctx, `SELECT coalesce((SELECT pid FROM pg_stat_activity
            WHERE datname=current_database() AND $1=ANY(pg_blocking_pids(pid)) LIMIT 1),0)`, blocker).Scan(&pid)
		if err != nil {
			t.Fatalf("未观察到预期的锁等待：%v", err)
		}
		if pid != 0 {
			return pid
		}
		select {
		case <-ctx.Done():
			t.Fatal("请求未按预期等待持锁事务")
		case <-tick.C:
		}
	}
}

// apiKeyRevocationRace 让撤销和事件事务分别先持锁，验证授权检查一直保护到写入提交。
func (f orgFixture) apiKeyRevocationRace(t *testing.T) {
	ctx := t.Context()
	owner, org, project := f.endpointProject(ctx, t, "key-race@example.com")
	base := projectBase(org, project)
	key, token := f.issueKey(ctx, t, base, owner, newAPIKey)
	sender := f.withIdempotencyKey("race")
	var wg sync.WaitGroup
	defer wg.Wait()
	// 撤销尚未提交时中间件仍能读到有效密钥，事件事务必须等锁释放后重新判定。
	revoke, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer revoke.Rollback(ctx)
	if _, err := revoke.Exec(ctx, "UPDATE api_keys SET revoked_at=clock_timestamp() WHERE id=$1", key.ID); err != nil {
		t.Fatal("设置撤销事务失败")
	}
	var denied *httptest.ResponseRecorder
	// 测试线程观察锁等待后提交撤销，等待此请求结束再检查响应。
	wg.Go(func() {
		denied = sender.call(ctx, "POST", externalEvents, token, paidEvent)
	})
	f.blockedBackend(ctx, t, int32(revoke.Conn().PgConn().PID()))
	if err := revoke.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	rejectedKey(t, denied)
	if len(pageJSON[eventSummary](t, f.call(ctx, "GET", base+"/events", owner.token, ""), 0)) != 0 {
		t.Fatal("等待撤销的事件仍然落库")
	}

	// 阻塞事件表写入，使事件请求已锁定密钥但仍未提交，随后发起真实撤销请求。
	second, active := f.issueKey(ctx, t, base, owner, `{"name":"second"}`)
	gate, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback(ctx)
	if _, err := gate.Exec(ctx, "LOCK TABLE events IN SHARE MODE"); err != nil {
		t.Fatal(err)
	}
	var accepted, revoked *httptest.ResponseRecorder
	// 请求持有密钥共享锁，写事件时等待测试线程打开闸门。
	wg.Go(func() {
		accepted = sender.call(ctx, "POST", externalEvents, active, paidEvent)
	})
	writer := f.blockedBackend(ctx, t, int32(gate.Conn().PgConn().PID()))
	// 撤销必须等待上面的写事务完成，不能先返回成功。
	wg.Go(func() {
		revoked = f.call(ctx, "POST", base+"/api-keys/"+second.ID+"/revoke", owner.token, "")
	})
	f.blockedBackend(ctx, t, writer)
	if err := gate.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	eventResponse(t, accepted, 202)
	keyStatus(t, revoked, 204)
	rejectedKey(t, sender.call(ctx, "POST", externalEvents, active, paidEvent))
}
