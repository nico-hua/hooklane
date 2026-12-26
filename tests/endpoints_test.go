//go:build integration

package tests

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

const endpointURL = "https://hooks.example.com/events"
const newEndpoint = `{"name":"订单","target_url":"https://hooks.example.com/events"}`

type endpointView struct {
	MaxConcurrency        int32     `json:"max_concurrency"`
	CircuitBreakerEnabled bool      `json:"circuit_breaker_enabled"`
	RateLimit             int32     `json:"rate_limit"`
	RateLimitBurst        int32     `json:"rate_limit_burst"`
	SigningEnabled        bool      `json:"signing_enabled"`
	ID                    string    `json:"id"`
	ProjectID             string    `json:"project_id"`
	Name                  string    `json:"name"`
	TargetURL             string    `json:"target_url"`
	Description           string    `json:"description"`
	Status                string    `json:"status"`
	CreatedAt             time.Time `json:"created_at"`
	UpdatedAt             time.Time `json:"updated_at"`
}

// endpointPath 拼接组织和项目共同限定的端点集合地址。
func endpointPath(org, project string) string {
	return orgPath + "/" + org + "/projects/" + project + "/endpoints"
}

// endpointProject 为每个场景创建独立的所有者、组织和项目。
func (f orgFixture) endpointProject(ctx context.Context, t *testing.T, email string) (owner orgAccount, org, project string) {
	t.Helper()
	owner = f.account(ctx, t, email)
	org = createdID(t, f.call(ctx, "POST", orgPath, owner.token, `{"name":"端点测试组织"}`))
	project = createdID(t, f.call(ctx, "POST", orgPath+"/"+org+"/projects", owner.token, `{"name":"端点测试项目"}`))
	return owner, org, project
}

// endpointLifecycle 验证同名创建竞争、并发部分更新、停用可见性及恢复，失败的改名不改变原记录。
func (f orgFixture) endpointLifecycle(t *testing.T) {
	ctx := t.Context()
	owner, org, project := f.endpointProject(ctx, t, "endpoint-life@example.com")
	path := endpointPath(org, project)
	if rows := orgJSON[[]endpointView](t, f.call(ctx, "GET", path, owner.token, ""), 200); rows == nil || len(rows) != 0 {
		t.Fatalf("新项目应返回空数组，实际为 %#v", rows)
	}
	created := f.competingPosts(ctx, [2]string{path, path}, owner.token, newEndpoint)
	result := created[oneWinner(t, created, 201, "endpoint_name_taken")]
	fields := orgJSON[map[string]json.RawMessage](t, result, 201)
	if len(fields) != 14 || string(fields["max_concurrency"]) != "2" || string(fields["circuit_breaker_enabled"]) != "false" ||
		string(fields["rate_limit"]) != "0" || string(fields["rate_limit_burst"]) != "0" ||
		string(fields["signing_enabled"]) != "true" || fields["secret"] == nil || string(fields["description"]) != `""` {
		t.Fatal("创建响应应含十三个公开字段和一次性密钥，默认并发上限为 2，描述为空且不限流")
	}
	e := orgJSON[endpointView](t, result, 201)
	if e.ID == "" || e.ProjectID != project || e.Name != "订单" || e.TargetURL != endpointURL ||
		e.Status != "active" || e.CreatedAt.IsZero() || e.UpdatedAt.Before(e.CreatedAt) {
		t.Fatalf("新建端点字段不正确：%+v", e)
	}
	if rows := orgJSON[[]endpointView](t, f.call(ctx, "GET", path, owner.token, ""), 200); len(rows) != 1 || rows[0] != e {
		t.Fatalf("并发创建后应只保留成功的端点，实际为 %+v", rows)
	}
	_, err := f.pool.Exec(ctx, "INSERT INTO endpoints(project_id,name,target_url) VALUES($1,$2,$3)", project, e.Name, endpointURL)
	var dbErr *pgconn.PgError
	if !errors.As(err, &dbErr) || dbErr.Code != "23505" || dbErr.ConstraintName != "endpoints_project_name_key" {
		t.Fatalf("数据库应拒绝同项目内重名：%v", err)
	}
	detail := path + "/" + e.ID
	// 两个请求分别修改名称和描述，各自只写一个结果槽位，主线程等候两个提交。
	start := make(chan struct{})
	var wg sync.WaitGroup
	var responses [2]*httptest.ResponseRecorder
	for i, body := range []string{`{"name":"发货"}`, `{"description":"同步发货事件"}`} {
		// 同一启动信号使两个请求同时竞争更新同一行。
		wg.Go(func() {
			<-start
			responses[i] = f.call(ctx, "PATCH", detail, owner.token, body)
		})
	}
	close(start)
	wg.Wait()
	for _, r := range responses {
		expectOrgStatus(t, r, 200, "")
	}
	merged := orgJSON[endpointView](t, f.call(ctx, "GET", detail, owner.token, ""), 200)
	if merged.Name != "发货" || merged.Description != "同步发货事件" || !merged.UpdatedAt.After(e.UpdatedAt) {
		t.Fatalf("并发更新丢失字段或未刷新时间：%+v", merged)
	}
	want := e
	want.Name, want.Description, want.UpdatedAt = merged.Name, merged.Description, merged.UpdatedAt
	if merged != want {
		t.Fatalf("部分更新修改了无关字段：%+v", merged)
	}
	second := orgJSON[endpointView](t, f.call(ctx, "POST", path, owner.token, `{"name":"已有","target_url":"https://hooks.example.com/new","description":"指定描述"}`), 201)
	if second.Description != "指定描述" {
		t.Fatalf("创建时指定的描述未保存：%+v", second)
	}
	expectOrgStatus(t, f.call(ctx, "PATCH", detail, owner.token, `{"name":"已有"}`), 409, "endpoint_name_taken")
	if got := orgJSON[endpointView](t, f.call(ctx, "GET", detail, owner.token, ""), 200); got != merged {
		t.Fatalf("改名冲突后端点发生改变：%+v", got)
	}
	disabled := orgJSON[endpointView](t, f.call(ctx, "PATCH", detail, owner.token,
		`{"target_url":"https://hooks.example.com/updated","status":"disabled","description":""}`), 200)
	want.TargetURL, want.Status, want.Description, want.UpdatedAt = "https://hooks.example.com/updated", "disabled", "", disabled.UpdatedAt
	if disabled != want || !disabled.UpdatedAt.After(merged.UpdatedAt) {
		t.Fatalf("停用时的部分更新有误：%+v", disabled)
	}
	rows := pageJSON[endpointView](t, f.call(ctx, "GET", path, owner.token, ""), 2)
	if len(rows) != 2 || rows[1] != disabled {
		t.Fatalf("停用的端点应继续显示在列表中：%+v", rows)
	}
	if got := orgJSON[endpointView](t, f.call(ctx, "GET", detail, owner.token, ""), 200); got != disabled {
		t.Fatalf("停用后不能读回端点：%+v", got)
	}
	active := orgJSON[endpointView](t, f.call(ctx, "PATCH", detail, owner.token, `{"status":"active"}`), 200)
	want.Status, want.UpdatedAt = "active", active.UpdatedAt
	if active != want || !active.UpdatedAt.After(disabled.UpdatedAt) {
		t.Fatalf("恢复启用后的字段有误：%+v", active)
	}
}

// endpointScope 检查成员只读、非成员不可见，以及组织、项目、端点的每一级归属匹配。
func (f orgFixture) endpointScope(t *testing.T) {
	ctx := t.Context()
	ownerA, orgA, projectA := f.endpointProject(ctx, t, "endpoint-a@example.com")
	ownerB, orgB, projectB := f.endpointProject(ctx, t, "endpoint-b@example.com")
	outsider := f.account(ctx, t, "endpoint-outsider@example.com")
	_, err := f.pool.Exec(ctx, `INSERT INTO organisation_members(organisation_id,user_id,role_type)
		VALUES ($1,$2,'member'),($3,$4,'member')`, orgA, ownerB.id, orgB, ownerA.id)
	if err != nil {
		t.Fatal(err)
	}
	sibling := createdID(t, f.call(ctx, "POST", orgPath+"/"+orgA+"/projects", ownerA.token, `{"name":"同组织第二个项目"}`))
	pathA, pathB, siblingPath := endpointPath(orgA, projectA), endpointPath(orgB, projectB), endpointPath(orgA, sibling)
	const limited = `{"name":"订单","target_url":"https://hooks.example.com/events","rate_limit":20,"rate_limit_burst":40,"circuit_breaker_enabled":true,"max_concurrency":3}`
	a := orgJSON[endpointView](t, f.call(ctx, "POST", pathA, ownerA.token, limited), 201)
	if a.RateLimit != 20 || a.RateLimitBurst != 40 || !a.CircuitBreakerEnabled || a.MaxConcurrency != 3 {
		t.Fatal("创建响应未返回端点限流、熔断及并发配置")
	}
	b := orgJSON[endpointView](t, f.call(ctx, "POST", pathB, ownerB.token, newEndpoint), 201)
	other := orgJSON[endpointView](t, f.call(ctx, "POST", siblingPath, ownerA.token, newEndpoint), 201)
	if other.Name != a.Name || other.ID == a.ID || other.ProjectID != sibling || b.Name != a.Name || b.ProjectID != projectB {
		t.Fatalf("不同项目的同名端点归属错误：%+v，%+v，%+v", a, b, other)
	}
	detail := pathA + "/" + a.ID
	for _, token := range []string{ownerA.token, ownerB.token} {
		rows := pageJSON[endpointView](t, f.call(ctx, "GET", pathA, token, ""), 1)
		got := orgJSON[endpointView](t, f.call(ctx, "GET", detail, token, ""), 200)
		if len(rows) != 1 || rows[0] != a || got != a {
			t.Fatalf("当前项目返回的端点不正确：列表 %+v，详情 %+v", rows, got)
		}
	}
	expectOrgStatus(t, f.call(ctx, "POST", detail+"/secret", "", ""), 401, "invalid_token")
	const breaker = "/circuit-breaker"
	expectOrgStatus(t, f.call(ctx, "GET", detail+breaker, "", ""), 401, "invalid_token")
	expectOrgStatus(t, f.call(ctx, "GET", detail+breaker, outsider.token, ""), 404, "not_found")
	expectOrgStatus(t, f.call(ctx, "PATCH", detail, ownerB.token, `{"circuit_breaker_enabled":false}`), 403, "forbidden")
	// 这里未注入 Redis，只有有权查询且实际开启的端点才会遇到 503。
	expectOrgStatus(t, f.call(ctx, "GET", detail+breaker, ownerB.token, ""), 503, "circuit_breaker_unavailable")
	expectOrgStatus(t, f.call(ctx, "GET", pathB+"/"+b.ID+breaker, ownerB.token, ""), 200, "")
	for _, invalid := range []string{"null", "0", `"true"`, "[]"} {
		expectOrgStatus(t, f.call(ctx, "PATCH", detail, ownerA.token, `{"circuit_breaker_enabled":`+invalid+"}"), 400, "invalid_input")
	}
	expectOrgStatus(t, f.call(ctx, "POST", detail+"/secret", ownerB.token, ""), 403, "forbidden")
	expectOrgStatus(t, f.call(ctx, "POST", detail+"/secret", outsider.token, ""), 404, "not_found")
	const patch = `{"description":"越权改动"}`
	const create = `{"name":"另一个端点","target_url":"https://hooks.example.com/new"}`
	expectOrgStatus(t, f.call(ctx, "POST", pathA, ownerB.token, create), 403, "forbidden")
	expectOrgStatus(t, f.call(ctx, "PATCH", detail, ownerB.token, patch), 403, "forbidden")
	expectOrgStatus(t, f.call(ctx, "PATCH", detail, ownerB.token, `{"rate_limit":1}`), 403, "forbidden")
	expectOrgStatus(t, f.call(ctx, "PATCH", detail, ownerB.token, `{"max_concurrency":1}`), 403, "forbidden")
	for _, tc := range []struct{ method, path, body string }{
		{"GET", pathA, ""}, {"POST", pathA, create}, {"GET", detail, ""}, {"PATCH", detail, patch},
	} {
		expectOrgStatus(t, f.call(ctx, tc.method, tc.path, outsider.token, tc.body), 404, "not_found")
	}
	// 操作者同时属于两个组织，单独校验其身份或单个项目 ID 不足以隔离资源。
	wrongOrg := endpointPath(orgA, projectB)
	expectOrgStatus(t, f.call(ctx, "GET", wrongOrg, ownerA.token, ""), 404, "not_found")
	expectOrgStatus(t, f.call(ctx, "POST", wrongOrg, ownerA.token, create), 404, "not_found")
	for _, wrong := range []string{wrongOrg + "/" + b.ID, pathA + "/" + b.ID, pathA + "/" + other.ID} {
		expectOrgStatus(t, f.call(ctx, "GET", wrong, ownerA.token, ""), 404, "not_found")
		expectOrgStatus(t, f.call(ctx, "GET", wrong+breaker, ownerA.token, ""), 404, "not_found")
		expectOrgStatus(t, f.call(ctx, "PATCH", wrong, ownerA.token, patch), 404, "not_found")
		expectOrgStatus(t, f.call(ctx, "POST", wrong+"/secret", ownerA.token, ""), 404, "not_found")
	}
	for _, check := range []struct {
		path string
		want endpointView
	}{{pathA, a}, {pathB, b}, {siblingPath, other}} {
		rows := orgJSON[[]endpointView](t, f.call(ctx, "GET", check.path, ownerA.token, ""), 200)
		if len(rows) != 1 || rows[0] != check.want {
			t.Fatalf("拒绝越权操作后端点发生变化：%+v", rows)
		}
	}
	changed := orgJSON[endpointView](t, f.call(ctx, "PATCH", detail, ownerA.token, `{"rate_limit":8}`), 200)
	if changed.RateLimit != 8 || changed.RateLimitBurst != 40 || changed.TargetURL != a.TargetURL || changed.MaxConcurrency != 3 {
		t.Fatal("更新速率不应覆盖容量、地址或并发上限")
	}
	resized := orgJSON[endpointView](t, f.call(ctx, "PATCH", detail, ownerA.token, `{"max_concurrency":1}`), 200)
	changed.MaxConcurrency, changed.UpdatedAt = 1, resized.UpdatedAt
	if resized != changed || orgJSON[endpointView](t, f.call(ctx, "GET", detail, ownerB.token, ""), 200) != resized {
		t.Fatal("更新并发上限后成员未读到新配置或其他字段被覆盖")
	}
	expectOrgStatus(t, f.call(ctx, "PATCH", detail, ownerA.token, `{"rate_limit":0}`), 400, "invalid_input")
	changed = orgJSON[endpointView](t, f.call(ctx, "PATCH", detail, ownerA.token, `{"rate_limit_burst":4}`), 200)
	if changed.RateLimit != 8 || changed.RateLimitBurst != 4 {
		t.Fatal("部分更新未保留原速率")
	}
	off := orgJSON[endpointView](t, f.call(ctx, "PATCH", detail, ownerA.token, `{"rate_limit":0,"rate_limit_burst":0}`), 200)
	if off.RateLimit != 0 || off.RateLimitBurst != 0 || !off.SigningEnabled {
		t.Fatal("关闭限流不应影响签名")
	}
}

// endpointPagination 以交错的创建时间与固定 UUID 验证排序、默认页、跨页偏移和页大小上限。
func (f orgFixture) endpointPagination(t *testing.T) {
	ctx := t.Context()
	owner, org, project := f.endpointProject(ctx, t, "endpoint-pagination@example.com")
	path := endpointPath(org, project)
	_, err := f.pool.Exec(ctx, `INSERT INTO endpoints(id,project_id,name,target_url,created_at)
		SELECT ('00000000-0000-4000-9000-' || lpad(i::text,12,'0'))::uuid,$1,'端点' || i::text,$2,
			timestamptz '2026-01-01 00:00Z' + ((i+1)%2)*interval '1 hour'
		FROM generate_series(1,101) i`, project, endpointURL)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, first := range []int{100, 101} {
		for i := first; i > 0; i -= 2 {
			names = append(names, fmt.Sprintf("端点%d", i))
		}
	}
	for _, page := range []struct {
		query      string
		start, end int
	}{
		{"", 0, 50}, {"?limit=100", 0, 100}, {"?limit=3&offset=49", 49, 52},
		{"?offset=100", 100, 101}, {"?offset=101", 101, 101},
	} {
		rows := pageJSON[endpointView](t, f.call(ctx, "GET", path+page.query, owner.token, ""), len(names))
		want := names[page.start:page.end]
		if rows == nil || len(rows) != len(want) {
			t.Fatalf("%s 返回 %d 行，期望长度为 %d 的数组", page.query, len(rows), len(want))
		}
		for i, row := range rows {
			if row.Name != want[i] || row.ProjectID != project {
				t.Fatalf("%s 第 %d 个端点为 %+v，期望 %s", page.query, i+1, row, want[i])
			}
		}
	}
	for _, query := range []string{"?limit=0", "?limit=101", "?offset=-1", "?limit=abc"} {
		expectOrgStatus(t, f.call(ctx, "GET", path+query, owner.token, ""), 400, "invalid_input")
	}
}

// endpointInput 经过真实鉴权链检查缺少令牌、非法 UUID、只读字段、无效 URL、空变更和显式空值。
func (f orgFixture) endpointInput(t *testing.T) {
	ctx := t.Context()
	owner, org, project := f.endpointProject(ctx, t, "endpoint-input@example.com")
	path := endpointPath(org, project)
	id := createdID(t, f.call(ctx, "POST", path, owner.token, newEndpoint))
	detail := path + "/" + id
	const change = `{"name":"已改"}`
	for _, tc := range []struct{ method, path, body string }{
		{"GET", path, ""}, {"POST", path, newEndpoint}, {"GET", detail, ""}, {"PATCH", detail, change},
	} {
		expectOrgStatus(t, f.call(ctx, tc.method, tc.path, "", tc.body), 401, "invalid_token")
		for _, invalid := range []string{org, project, id} {
			if strings.Contains(tc.path, invalid) {
				badPath := strings.Replace(tc.path, invalid, "wrong-id", 1)
				expectOrgStatus(t, f.call(ctx, tc.method, badPath, owner.token, tc.body), 400, "invalid_input")
			}
		}
	}
	for _, badURL := range []string{"", "webhooks/events", "https://", "ftp://hooks.example.com/events",
		"https://user@hooks.example.com/events", "https://hooks.example.com/events#section"} {
		body := fmt.Sprintf(`{"name":"无效 URL","target_url":%q}`, badURL)
		expectOrgStatus(t, f.call(ctx, "POST", path, owner.token, body), 400, "invalid_input")
		expectOrgStatus(t, f.call(ctx, "PATCH", detail, owner.token, body), 400, "invalid_input")
	}
	for _, value := range []string{"0", "-1", "1.5", "2147483648", `"2"`, "null", "false"} {
		body := fmt.Sprintf(`{"name":"无效并发","target_url":%q,"max_concurrency":%s}`, endpointURL, value)
		expectOrgStatus(t, f.call(ctx, "POST", path, owner.token, body), 400, "invalid_input")
		expectOrgStatus(t, f.call(ctx, "PATCH", detail, owner.token, `{"max_concurrency":`+value+`}`), 400, "invalid_input")
	}
	for _, bad := range []string{
		`{"name":"缺少 URL"}`, `{"target_url":"https://hooks.example.com"}`,
		`{"name":"无效","target_url":"https://hooks.example.com","description":null}`,
		`{"name":"无效","target_url":"https://hooks.example.com","project_id":"ignored"}`,
	} {
		expectOrgStatus(t, f.call(ctx, "POST", path, owner.token, bad), 400, "invalid_input")
	}
	for _, bad := range []string{
		`{}`, `{"id":"ignored"}`, `{"created_at":"2026-01-01T00:00:00Z"}`, `{"status":"paused"}`,
		`{"description":null}`, `{"target_url":null}`, `{"name":null}`, `{"status":null}`,
		`{"rate_limit":10}`, `{"rate_limit_burst":1}`, `{"rate_limit":true}`, `{"rate_limit_burst":null}`,
		`{"rate_limit":"5","rate_limit_burst":2}`, `{"rate_limit":1,"rate_limit_burst":10001}`,
	} {
		expectOrgStatus(t, f.call(ctx, "PATCH", detail, owner.token, bad), 400, "invalid_input")
	}
}
