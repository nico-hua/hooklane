//go:build integration

package tests

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nico-hua/hooklane/internal/endpoint_secrets"
	"github.com/testcontainers/testcontainers-go"
	tcpg "github.com/testcontainers/testcontainers-go/modules/postgres"
)

const (
	orgPath   = "/v1/organisations"
	inboxPath = "/v1/me/organisation-invites"
)

type orgFixture struct {
	pool    *pgxpool.Pool
	router  http.Handler
	key     []byte
	secrets *endpointsecrets.Service
}

type orgAccount struct{ id, token string }

type orgSummary struct {
	ID   string
	Name string
	Role string `json:"role_type"`
}

type inboxInvite struct {
	ID        string
	Name      string    `json:"organisation_name"`
	Inviter   string    `json:"inviter_email"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

// newOrgFixture 为每组集成测试创建独立的 PostgreSQL 和生产路由，结束时先关连接池再清理容器。
func newOrgFixture(t *testing.T) orgFixture {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	schema, err := filepath.Abs("../sql/schema")
	if err != nil {
		t.Fatal(err)
	}
	db, err := tcpg.Run(ctx, "postgres:17.12-bookworm",
		tcpg.WithOrderedInitScripts(filepath.Join(schema, "users.sql"), filepath.Join(schema, "organisations.sql"),
			filepath.Join(schema, "projects.sql"), filepath.Join(schema, "endpoints.sql"),
			filepath.Join(schema, "subscriptions.sql"), filepath.Join(schema, "events.sql"),
			filepath.Join(schema, "event_deliveries.sql"), filepath.Join(schema, "api_keys.sql"),
			filepath.Join(schema, "outbox_events.sql"), filepath.Join(schema, "delivery_leases.sql"),
			filepath.Join(schema, "delivery_attempts.sql"),
			filepath.Join(schema, "endpoint_secrets.sql"),
			filepath.Join(schema, "delivery_retries.sql"), filepath.Join(schema, "endpoint_rate_limits.sql"),
			filepath.Join(schema, "endpoint_circuit_breaker.sql"), filepath.Join(schema, "endpoint_concurrency.sql"),
			filepath.Join(schema, "outbox_scheduling.sql"),
			filepath.Join(schema, "outbox_tracing.sql"),
			filepath.Join(schema, "outbox_cleanup.sql")),
		tcpg.BasicWaitStrategies())
	testcontainers.CleanupContainer(t, db)
	if err != nil {
		t.Fatal(err)
	}
	dsn, err := db.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatal("无法读取临时数据库地址")
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal("无法打开临时连接池")
	}
	t.Cleanup(pool.Close)
	key := make([]byte, 32)
	rand.Read(key)
	secrets := testSecrets(t)
	router := newTestRouter(t, pool, key, secrets)
	return orgFixture{pool, router, key, secrets}
}

// TestOrganisations 使用同一临时数据库验证 HTTP 权限、邀请和并发写入，子测试各自建立账户。
func TestOrganisations(t *testing.T) {
	f := newOrgFixture(t)
	t.Run("authentication", f.authentication)
	t.Run("creation", f.creation)
	t.Run("creationRollback", f.creationRollback)
	t.Run("acceptRollback", f.acceptRollback)
	t.Run("constraints", f.constraints)
	t.Run("invitationAndRoles", f.invitationAndRoles)
	t.Run("memberRosterAndRemoval", f.memberRosterAndRemoval)
	t.Run("expiryAndReinvite", f.expiryAndReinvite)
	t.Run("concurrentDecisions", f.concurrentDecisions)
	t.Run("projectLifecycle", f.projectLifecycle)
	t.Run("projectScope", f.projectScope)
	t.Run("projectPagination", f.projectPagination)
	t.Run("endpointLifecycle", f.endpointLifecycle)
	t.Run("endpointSecrets", f.endpointSecrets)
	t.Run("endpointInput", f.endpointInput)
	t.Run("endpointScope", f.endpointScope)
	t.Run("endpointPagination", f.endpointPagination)
	t.Run("subscriptionLifecycle", f.subscriptionLifecycle)
	t.Run("subscriptionInput", f.subscriptionInput)
	t.Run("subscriptionScope", f.subscriptionScope)
	t.Run("subscriptionMatches", f.subscriptionMatches)
	t.Run("outboxRouting", f.outboxRouting)
	t.Run("eventRouting", f.eventRouting)
	t.Run("eventRollbackAndConcurrency", f.eventRollbackAndConcurrency)
	t.Run("eventInput", f.eventInput)
	t.Run("eventScope", f.eventScope)
	t.Run("eventPagination", f.eventPagination)
	t.Run("apiKeyLifecycle", f.apiKeyLifecycle)
	t.Run("apiKeyScope", f.apiKeyScope)
	t.Run("apiKeyEvents", f.apiKeyEvents)
	t.Run("apiKeyRevocationRace", f.apiKeyRevocationRace)
	t.Run("outboxBackfill", f.outboxBackfill)
}

// acceptRollback 验证新增成员失败时，邀请仍可处理，随后重试能完成接受。
func (f orgFixture) acceptRollback(t *testing.T) {
	ctx := t.Context()
	owner := f.account(ctx, t, "accept-rollback-owner@example.com")
	target := f.account(ctx, t, "accept-rollback-member@example.com")
	org := createdID(t, f.call(ctx, "POST", orgPath, owner.token, `{"name":"邀请回滚验证"}`))
	id := createdID(t, f.call(ctx, "POST", orgPath+"/"+org+"/invites", owner.token, `{"email":"accept-rollback-member@example.com"}`))
	path := inboxPath + "/" + id + "/accept"
	if _, err := f.pool.Exec(ctx, "ALTER TABLE organisation_members ADD CONSTRAINT fail_accept CHECK (role_type <> 'member') NOT VALID"); err != nil {
		t.Fatal(err)
	}
	rec := f.call(ctx, "POST", path, target.token, "")
	if _, err := f.pool.Exec(ctx, "ALTER TABLE organisation_members DROP CONSTRAINT fail_accept"); err != nil {
		t.Fatal(err)
	}
	expectOrgStatus(t, rec, 500, "internal_error")
	f.expectDecision(ctx, t, id, "pending", 0)
	expectOrgStatus(t, f.call(ctx, "POST", path, target.token, ""), 204, "")
	f.expectDecision(ctx, t, id, "accepted", 1)
}

// account 建立隔离的已注册用户，令牌的签名与真实中间件一致。
func (f orgFixture) account(ctx context.Context, t *testing.T, email string) orgAccount {
	t.Helper()
	var a orgAccount
	err := f.pool.QueryRow(ctx, "INSERT INTO users(email,password_hash) VALUES($1,'fixture') RETURNING id::text", email).Scan(&a.id)
	if err != nil {
		t.Fatal(err)
	}
	claims := jwt.RegisteredClaims{Subject: a.id, ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour))}
	a.token, err = jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(f.key)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// call 将请求交给完整的 Gin 处理链，并将调用方上下文传给数据库操作。
func (f orgFixture) call(ctx context.Context, method, path, token, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	f.router.ServeHTTP(rec, req)
	return rec
}

// expectOrgStatus 核对状态码、错误码和空正文约定，确保错误响应不泄露资源总数。
func expectOrgStatus(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("状态码为 %d，期望 %d", rec.Code, status)
	}
	if status == 204 && rec.Body.Len() != 0 {
		t.Fatalf("204 携带了 %d 字节正文", rec.Body.Len())
	}
	if status >= 400 && len(rec.Header().Values("X-Total-Count")) != 0 {
		t.Fatalf("错误响应 %d 不应返回 X-Total-Count", status)
	}
	if code != "" {
		var failure struct{ Code string }
		if err := json.Unmarshal(rec.Body.Bytes(), &failure); err != nil || failure.Code != code {
			t.Fatalf("期望错误码 %s，实际为 %q", code, failure.Code)
		}
	}
}

// orgJSON 读取已验证状态的响应，解析失败会中止当前测试。
func orgJSON[T any](t *testing.T, rec *httptest.ResponseRecorder, status int) T {
	t.Helper()
	expectOrgStatus(t, rec, status, "")
	var data T
	if err := json.Unmarshal(rec.Body.Bytes(), &data); err != nil {
		t.Fatalf("无法解析响应，HTTP 状态码 %d，错误类型 %T", rec.Code, err)
	}
	return data
}

// pageJSON 核对分页前的可见记录总数，同时验证分页响应仍使用原有的 JSON 数组。
func pageJSON[T any](t *testing.T, rec *httptest.ResponseRecorder, total int) []T {
	t.Helper()
	rows := orgJSON[[]T](t, rec, 200)
	if got := rec.Header().Values("X-Total-Count"); len(got) != 1 || got[0] != strconv.Itoa(total) {
		t.Fatalf("X-Total-Count 为 %q，期望 %d", got, total)
	}
	return rows
}

// createdID 读取新建资源的 ID，供后续 HTTP 请求和数据库断言使用。
func createdID(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	data := orgJSON[struct{ ID string }](t, rec, 201)
	if data.ID == "" {
		t.Fatal("创建成功后未返回 ID")
	}
	return data.ID
}

// competingPosts 同时释放两个就绪的请求，在二者均返回后按入参顺序提供结果。
func (f orgFixture) competingPosts(ctx context.Context, paths [2]string, token, body string) [2]*httptest.ResponseRecorder {
	start := make(chan struct{})
	var ready, done sync.WaitGroup
	var results [2]*httptest.ResponseRecorder
	ready.Add(len(paths))
	for i, path := range paths {
		// 每个请求只写自己的结果槽位，测试线程等待两个请求均归还连接。
		done.Go(func() {
			ready.Done()
			<-start
			results[i] = f.call(ctx, "POST", path, token, body)
		})
	}
	ready.Wait()
	close(start)
	done.Wait()
	return results
}

// oneWinner 验证竞争中一次成功且另一次冲突，返回成功请求的位置以检查数据库状态。
func oneWinner(t *testing.T, results [2]*httptest.ResponseRecorder, success int, conflict string) int {
	t.Helper()
	winner := 0
	if results[1].Code == success {
		winner = 1
	}
	expectOrgStatus(t, results[winner], success, "")
	expectOrgStatus(t, results[1-winner], 409, conflict)
	return winner
}

// authentication 检查每条组织路由及邀请操作都需要已验证的身份。
func (f orgFixture) authentication(t *testing.T) {
	id := "00000000-0000-0000-0000-000000000001"
	for _, route := range []struct{ method, path string }{
		{"GET", orgPath}, {"POST", orgPath}, {"POST", orgPath + "/" + id + "/invites"},
		{"GET", orgPath + "/" + id + "/members"}, {"DELETE", orgPath + "/" + id + "/members/" + id},
		{"GET", orgPath + "/" + id + "/projects"}, {"POST", orgPath + "/" + id + "/projects"},
		{"GET", orgPath + "/" + id + "/projects/" + id}, {"PATCH", orgPath + "/" + id + "/projects/" + id},
		{"GET", inboxPath}, {"POST", inboxPath + "/" + id + "/accept"}, {"POST", inboxPath + "/" + id + "/decline"},
	} {
		expectOrgStatus(t, f.call(t.Context(), route.method, route.path, "", ""), 401, "invalid_token")
	}
}

// memberRosterAndRemoval 验证组织内的公开成员列表和移除权限，以及共享成员在另一组织中的归属。
func (f orgFixture) memberRosterAndRemoval(t *testing.T) {
	ctx := t.Context()
	const (
		ownerEmail = "z-owner@roster.example"
		firstEmail = "a-member@roster.example"
		lastEmail  = "b-member@roster.example"
		otherEmail = "other-owner@roster.example"
	)
	owner := f.account(ctx, t, ownerEmail)
	first := f.account(ctx, t, firstEmail)
	last := f.account(ctx, t, lastEmail)
	other := f.account(ctx, t, otherEmail)
	org := createdID(t, f.call(ctx, "POST", orgPath, owner.token, `{"name":"成员列表"}`))
	otherOrg := createdID(t, f.call(ctx, "POST", orgPath, other.token, `{"name":"其他组织"}`))
	// 每次通过真实邀请和接受流程加入成员；同一账户可以出现在两份名单中。
	join := func(orgID, ownerToken, email, memberToken string) {
		t.Helper()
		id := createdID(t, f.call(ctx, "POST", orgPath+"/"+orgID+"/invites", ownerToken, `{"email":"`+email+`"}`))
		expectOrgStatus(t, f.call(ctx, "POST", inboxPath+"/"+id+"/accept", memberToken, ""), 204, "")
	}
	join(org, owner.token, lastEmail, last.token)
	join(org, owner.token, firstEmail, first.token)
	join(otherOrg, other.token, firstEmail, first.token)

	path := orgPath + "/" + org + "/members"
	otherPath := orgPath + "/" + otherOrg + "/members"
	ownerRow := map[string]string{"user_id": owner.id, "email": ownerEmail, "role_type": "owner"}
	firstRow := map[string]string{"user_id": first.id, "email": firstEmail, "role_type": "member"}
	lastRow := map[string]string{"user_id": last.id, "email": lastEmail, "role_type": "member"}
	otherRow := map[string]string{"user_id": other.id, "email": otherEmail, "role_type": "owner"}
	// 按顺序比较所有公开字段，同时防止返回额外的账户资料。
	expectRoster := func(rosterPath, token string, want ...map[string]string) {
		t.Helper()
		got := orgJSON[[]map[string]string](t, f.call(ctx, "GET", rosterPath, token, ""), 200)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("成员列表为 %+v，期望 %+v", got, want)
		}
	}
	expectRoster(path, owner.token, ownerRow, firstRow, lastRow)
	expectRoster(path, last.token, ownerRow, firstRow, lastRow)
	expectOrgStatus(t, f.call(ctx, "GET", path, other.token, ""), 404, "not_found")
	expectOrgStatus(t, f.call(ctx, "DELETE", path+"/"+first.id, other.token, ""), 404, "not_found")
	expectOrgStatus(t, f.call(ctx, "DELETE", otherPath+"/"+first.id, owner.token, ""), 404, "not_found")
	expectOrgStatus(t, f.call(ctx, "DELETE", path+"/"+other.id, owner.token, ""), 404, "not_found")
	expectOrgStatus(t, f.call(ctx, "DELETE", path+"/"+first.id, last.token, ""), 403, "forbidden")
	expectOrgStatus(t, f.call(ctx, "DELETE", path+"/"+owner.id, owner.token, ""), 409, "owner_protected")

	expectOrgStatus(t, f.call(ctx, "DELETE", path+"/"+first.id, owner.token, ""), 204, "")
	expectOrgStatus(t, f.call(ctx, "DELETE", path+"/"+first.id, owner.token, ""), 404, "not_found")
	expectOrgStatus(t, f.call(ctx, "GET", path, first.token, ""), 404, "not_found")
	expectRoster(path, owner.token, ownerRow, lastRow)
	expectRoster(otherPath, first.token, otherRow, firstRow)
	orgs := orgJSON[[]orgSummary](t, f.call(ctx, "GET", orgPath, first.token, ""), 200)
	if len(orgs) != 1 || orgs[0] != (orgSummary{otherOrg, "其他组织", "member"}) {
		t.Fatalf("移除后的账户应只属于另一组织，实际为 %+v", orgs)
	}
	join(org, owner.token, firstEmail, first.token)
	expectRoster(path, first.token, ownerRow, firstRow, lastRow)
}

// creation 验证名称规范化和创建竞争，并在数据库与成员列表中核对唯一的归属。
func (f orgFixture) creation(t *testing.T) {
	ctx := t.Context()
	a := f.account(ctx, t, "creator@example.com")
	list := orgJSON[[]orgSummary](t, f.call(ctx, "GET", orgPath, a.token, ""), 200)
	if list == nil || len(list) != 0 {
		t.Fatalf("新用户的组织列表应为空数组，实际为 %#v", list)
	}
	expectOrgStatus(t, f.call(ctx, "POST", orgPath, a.token, `{"name":"  "}`), 400, "invalid_input")
	name := strings.Repeat("组", 100)
	expectOrgStatus(t, f.call(ctx, "POST", orgPath, a.token, `{"name":"`+name+`组"}`), 400, "invalid_input")
	results := f.competingPosts(ctx, [2]string{orgPath, orgPath}, a.token, `{"name":"  `+name+`  "}`)
	id := createdID(t, results[oneWinner(t, results, 201, "owner_exists")])
	list = orgJSON[[]orgSummary](t, f.call(ctx, "GET", orgPath, a.token, ""), 200)
	if len(list) != 1 || list[0] != (orgSummary{id, name, "owner"}) {
		t.Fatalf("创建者的列表异常：%+v", list)
	}
	var orgs, owners int
	err := f.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM organisations WHERE owner_id=$1),
		(SELECT count(*) FROM organisation_members WHERE organisation_id=$2 AND user_id=$1 AND role_type='owner')`, a.id, id).Scan(&orgs, &owners)
	if err != nil || orgs != 1 || owners != 1 {
		t.Fatalf("并发创建后组织数为 %d，owner 行数为 %d，错误为 %v", orgs, owners, err)
	}
}

// creationRollback 暂时让成员写入失败，验证组织插入也回滚，移除故障后可再次创建。
func (f orgFixture) creationRollback(t *testing.T) {
	ctx := t.Context()
	a := f.account(ctx, t, "rollback@example.com")
	if _, err := f.pool.Exec(ctx, "ALTER TABLE organisation_members ADD CONSTRAINT reject_test_insert CHECK (false) NOT VALID"); err != nil {
		t.Fatal(err)
	}
	rec := f.call(ctx, "POST", orgPath, a.token, `{"name":"回滚验证"}`)
	if _, err := f.pool.Exec(ctx, "ALTER TABLE organisation_members DROP CONSTRAINT reject_test_insert"); err != nil {
		t.Fatal(err)
	}
	expectOrgStatus(t, rec, 500, "")
	var count int
	if err := f.pool.QueryRow(ctx, "SELECT count(*) FROM organisations WHERE owner_id=$1", a.id).Scan(&count); err != nil || count != 0 {
		t.Fatalf("故障后组织数为 %d，错误为 %v", count, err)
	}
	createdID(t, f.call(ctx, "POST", orgPath, a.token, `{"name":"回滚验证"}`))
}

// constraints 绕过应用层直接写库，确认角色、所有权、成员身份及待处理邀请的数据库约束。
func (f orgFixture) constraints(t *testing.T) {
	ctx := t.Context()
	owner := f.account(ctx, t, "constraints-owner@example.com")
	other := f.account(ctx, t, "constraints-other@example.com")
	org := createdID(t, f.call(ctx, "POST", orgPath, owner.token, `{"name":"约束验证"}`))
	const addMember = "INSERT INTO organisation_members(organisation_id,user_id,role_type) VALUES ($1,$2,$3)"
	const addInvite = "INSERT INTO organisation_invites(organisation_id,inviter_id,invitee_id) VALUES ($1,$2,$3)"
	createdID(t, f.call(ctx, "POST", orgPath+"/"+org+"/invites", owner.token, `{"email":"constraints-other@example.com"}`))
	for _, tc := range []struct {
		name, code, sql string
		args            []any
	}{
		{"重复创建", "23505", "INSERT INTO organisations(name,owner_id) VALUES ('另一组织',$1)", []any{owner.id}},
		{"空组织名", "23514", "INSERT INTO organisations(name,owner_id) VALUES ('',$1)", []any{other.id}},
		{"组织名含首尾空白", "23514", "INSERT INTO organisations(name,owner_id) VALUES ($1,$2)", []any{"\t团队　", other.id}},
		{"无效角色", "23514", addMember, []any{org, other.id, "admin"}},
		{"同一组织第二个所有者", "23505", addMember, []any{org, other.id, "owner"}},
		{"同一成员重复归属", "23505", addMember, []any{org, owner.id, "member"}},
		{"不存在的用户", "23503", addMember, []any{org, "00000000-0000-0000-0000-000000000099", "member"}},
		{"重复待处理邀请", "23505", addInvite, []any{org, owner.id, other.id}},
		{"无效邀请状态", "23514", "UPDATE organisation_invites SET status='unknown' WHERE organisation_id=$1", []any{org}},
	} {
		_, err := f.pool.Exec(ctx, tc.sql, tc.args...)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != tc.code {
			t.Errorf("%s：期望 SQLSTATE %s，实际为 %v", tc.name, tc.code, err)
		}
	}
}

// receivedInvites 通过站内通知接口读取当前用户的邀请，空列表也应编码为数组。
func (f orgFixture) receivedInvites(ctx context.Context, t *testing.T, token string) []inboxInvite {
	t.Helper()
	list := orgJSON[[]inboxInvite](t, f.call(ctx, "GET", inboxPath, token, ""), 200)
	if list == nil {
		t.Fatal("邀请列表为空时应返回数组")
	}
	return list
}

// invitationAndRoles 验证邮箱规范化、并发去重、通知可见性，以及同一账户在两个组织中的独立角色。
func (f orgFixture) invitationAndRoles(t *testing.T) {
	ctx := t.Context()
	owner := f.account(ctx, t, "alpha-owner@example.com")
	member := f.account(ctx, t, "beta-owner@example.com")
	third := f.account(ctx, t, "observer@example.com")
	alpha := createdID(t, f.call(ctx, "POST", orgPath, owner.token, `{"name":"Alpha"}`))
	path := orgPath + "/" + alpha + "/invites"
	for _, tc := range []struct {
		token, body, code string
		status            int
	}{
		{owner.token, `{"email":"bad address"}`, "invalid_input", 400},
		{owner.token, `{"email":"nobody@example.com"}`, "email_not_found", 404},
		{owner.token, `{"email":" ALPHA-owner@Example.com "}`, "self_invite", 400},
		{third.token, `{"email":"nobody@example.com"}`, "not_found", 404},
	} {
		expectOrgStatus(t, f.call(ctx, "POST", path, tc.token, tc.body), tc.status, tc.code)
	}
	expectOrgStatus(t, f.call(ctx, "POST", orgPath+"/bad-id/invites", owner.token, `{"email":"observer@example.com"}`), 404, "not_found")
	body := `{"email":"  BETA-Owner@Example.COM  "}`
	results := f.competingPosts(ctx, [2]string{path, path}, owner.token, body)
	id := createdID(t, results[oneWinner(t, results, 201, "invite_pending")])
	pending := f.receivedInvites(ctx, t, member.token)
	if len(pending) != 1 || pending[0].ID != id || pending[0].Name != "Alpha" || pending[0].Inviter != "alpha-owner@example.com" ||
		pending[0].CreatedAt.IsZero() || pending[0].ExpiresAt.Sub(pending[0].CreatedAt) != 14*24*time.Hour {
		t.Fatalf("受邀人的通知内容错误：%+v", pending)
	}
	for _, token := range []string{owner.token, third.token} {
		if list := f.receivedInvites(ctx, t, token); len(list) != 0 {
			t.Fatalf("他人可见的邀请：%+v", list)
		}
		for _, action := range []string{"accept", "decline"} {
			expectOrgStatus(t, f.call(ctx, "POST", inboxPath+"/"+id+"/"+action, token, ""), 404, "not_found")
		}
	}
	expectOrgStatus(t, f.call(ctx, "POST", inboxPath+"/"+id+"/accept", member.token, ""), 204, "")
	f.expectDecision(ctx, t, id, "accepted", 1)
	expectOrgStatus(t, f.call(ctx, "POST", inboxPath+"/"+id+"/accept", member.token, ""), 409, "invite_handled")
	if list := f.receivedInvites(ctx, t, member.token); len(list) != 0 {
		t.Fatalf("接受后仍返回邀请：%+v", list)
	}
	expectOrgStatus(t, f.call(ctx, "POST", path, owner.token, body), 409, "already_member")
	expectOrgStatus(t, f.call(ctx, "POST", path, member.token, `{"email":"observer@example.com"}`), 403, "forbidden")
	beta := createdID(t, f.call(ctx, "POST", orgPath, member.token, `{"name":"Beta"}`))
	orgs := orgJSON[[]orgSummary](t, f.call(ctx, "GET", orgPath, member.token, ""), 200)
	want := map[string]orgSummary{alpha: {alpha, "Alpha", "member"}, beta: {beta, "Beta", "owner"}}
	for _, got := range orgs {
		if expected, ok := want[got.ID]; !ok || got != expected {
			t.Fatalf("组织角色错误：%+v", got)
		}
		delete(want, got.ID)
	}
	if len(want) > 0 {
		t.Fatalf("所属组织列表缺少 %v", want)
	}
	if orgs := orgJSON[[]orgSummary](t, f.call(ctx, "GET", orgPath, third.token, ""), 200); len(orgs) != 0 {
		t.Fatalf("非成员可见的组织：%+v", orgs)
	}
}

// expectDecision 联合检查邀请状态、响应时间和受邀人成员数，捕获部分提交或重复写入。
func (f orgFixture) expectDecision(ctx context.Context, t *testing.T, id, status string, members int) {
	t.Helper()
	var got string
	var timely bool
	var count int
	err := f.pool.QueryRow(ctx, `SELECT i.status,
		CASE WHEN i.status IN ('accepted','declined') THEN
			i.responded_at IS NOT NULL AND i.responded_at >= i.created_at AND i.responded_at <= clock_timestamp()
		ELSE i.responded_at IS NULL END,
		(SELECT count(*) FROM organisation_members m WHERE m.organisation_id=i.organisation_id AND m.user_id=i.invitee_id)
		FROM organisation_invites i WHERE i.id=$1`, id).Scan(&got, &timely, &count)
	if err != nil || got != status || !timely || count != members {
		t.Fatalf("邀请状态为 %q，响应时间有效为 %t，成员数为 %d；期望 %q 和 %d，错误为 %v", got, timely, count, status, members, err)
	}
}

// expiryAndReinvite 以数据库时间制造过期邀请，覆盖直接重邀、过期响应、拒绝后重邀三条路径。
func (f orgFixture) expiryAndReinvite(t *testing.T) {
	ctx := t.Context()
	owner := f.account(ctx, t, "expiry-owner@example.com")
	member := f.account(ctx, t, "expiry-member@example.com")
	org := createdID(t, f.call(ctx, "POST", orgPath, owner.token, `{"name":"过期验证"}`))
	path := orgPath + "/" + org + "/invites"
	const body = `{"email":"expiry-member@example.com"}`
	first := createdID(t, f.call(ctx, "POST", path, owner.token, body))
	// 同步移动两端时间保留原始有效期，不需要真实等待十四天。
	expire := func(id string) {
		t.Helper()
		tag, err := f.pool.Exec(ctx, `UPDATE organisation_invites SET created_at=created_at-interval '15 days',
			expires_at=expires_at-interval '15 days' WHERE id=$1 AND expires_at-created_at=interval '336 hours'`, id)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("数据库记录应具有完整的十四天有效期，受影响行数为 %d，错误为 %v", tag.RowsAffected(), err)
		}
	}
	expire(first)
	if list := f.receivedInvites(ctx, t, member.token); len(list) != 0 {
		t.Fatalf("过期邀请仍出现在通知中：%+v", list)
	}
	second := createdID(t, f.call(ctx, "POST", path, owner.token, body))
	f.expectDecision(ctx, t, first, "expired", 0)
	expire(second)
	expectOrgStatus(t, f.call(ctx, "POST", inboxPath+"/"+second+"/accept", member.token, ""), 410, "invite_expired")
	f.expectDecision(ctx, t, second, "expired", 0)
	third := createdID(t, f.call(ctx, "POST", path, owner.token, body))
	expectOrgStatus(t, f.call(ctx, "POST", inboxPath+"/"+third+"/decline", member.token, ""), 204, "")
	f.expectDecision(ctx, t, third, "declined", 0)
	expectOrgStatus(t, f.call(ctx, "POST", inboxPath+"/"+third+"/accept", member.token, ""), 409, "invite_handled")
	fourth := createdID(t, f.call(ctx, "POST", path, owner.token, body))
	list := f.receivedInvites(ctx, t, member.token)
	if len(list) != 1 || list[0].ID != fourth || fourth == third {
		t.Fatalf("重新邀请后应只显示新通知，实际为 %+v", list)
	}
}

// concurrentDecisions 验证同时接受和拒绝只有一个成功响应，成员行与最终邀请状态一致。
func (f orgFixture) concurrentDecisions(t *testing.T) {
	ctx := t.Context()
	owner := f.account(ctx, t, "race-owner@example.com")
	member := f.account(ctx, t, "race-member@example.com")
	org := createdID(t, f.call(ctx, "POST", orgPath, owner.token, `{"name":"并发验证"}`))
	id := createdID(t, f.call(ctx, "POST", orgPath+"/"+org+"/invites", owner.token, `{"email":"race-member@example.com"}`))
	path := inboxPath + "/" + id
	responses := f.competingPosts(ctx, [2]string{path + "/accept", path + "/decline"}, member.token, "")
	if oneWinner(t, responses, 204, "invite_handled") == 0 {
		f.expectDecision(ctx, t, id, "accepted", 1)
	} else {
		f.expectDecision(ctx, t, id, "declined", 0)
	}
}
